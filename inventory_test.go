// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"testing"

	"github.com/google/uuid"
	"sigs.k8s.io/yaml"
)

func secretSourceFromYAML(t *testing.T, space, unit string, targetID uuid.UUID, target, manifest string) *secretSource {
	t.Helper()
	var resource map[string]any
	if err := yaml.Unmarshal([]byte(manifest), &resource); err != nil {
		t.Fatal(err)
	}
	metadata, _ := resource["metadata"].(map[string]any)
	name, _ := metadata["name"].(string)
	namespace, _ := metadata["namespace"].(string)
	kind, _ := resource["kind"].(string)
	return &secretSource{
		k8sResource: &k8sResource{
			Space: space, Unit: unit, Target: target, Namespace: namespace, Name: name, Kind: kind,
			SpaceID: uuid.NewSHA1(uuid.Nil, []byte(space)), Resource: resource,
		},
		TargetID: targetID,
	}
}

const testExternalSecret = `
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: app-secrets
  namespace: app
spec:
  secretStoreRef:
    name: aws-ssm
    kind: SecretStore
  target:
    name: app-env
  data:
    - secretKey: TOKEN
      remoteRef:
        key: /app/token
    - secretKey: SHARED
      remoteRef:
        key: /shared/key
        property: password
    - secretKey: GENERATED
      remoteRef:
        key: ignored
      sourceRef:
        generatorRef:
          kind: Password
          name: generator
  dataFrom:
    - extract:
        key: /app/bundle
    - find:
        path: /app/certs
        name:
          regexp: ".*-cert$"
`

const testSecondExternalSecret = `
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: other-secrets
  namespace: app
spec:
  secretStoreRef:
    name: aws-ssm
  data:
    - secretKey: SHARED
      remoteRef:
        key: /shared/key
    - secretKey: CLUSTER
      remoteRef:
        key: /cluster/key
      sourceRef:
        storeRef:
          name: cluster-store
          kind: ClusterSecretStore
`

const testSecretStore = `
apiVersion: external-secrets.io/v1
kind: SecretStore
metadata:
  name: aws-ssm
  namespace: app
spec:
  provider:
    aws:
      service: ParameterStore
      region: us-east-2
      prefix: /env
`

func findSecretEntry(entries []*secretEntry, target, key string) *secretEntry {
	for _, entry := range entries {
		if entry.Target == target && entry.Key == key {
			return entry
		}
	}
	return nil
}

func TestBuildSecretEntries(t *testing.T) {
	prod := uuid.New()
	externalSecrets := []*secretSource{
		secretSourceFromYAML(t, "app-prod", "secrets", prod, "prod/cluster", testExternalSecret),
		secretSourceFromYAML(t, "app-prod", "more-secrets", prod, "prod/cluster", testSecondExternalSecret),
	}
	stores := []*secretSource{
		secretSourceFromYAML(t, "app-prod", "store", prod, "prod/cluster", testSecretStore),
	}
	entries, _ := buildSecretEntries(secretInputs{ExternalSecrets: externalSecrets, Stores: stores})

	// The generator entry reads no store, and /shared/key is one secret used twice.
	if len(entries) != 5 {
		t.Fatalf("got %d entries, want 5: %+v", len(entries), entries)
	}

	shared := findSecretEntry(entries, "prod/cluster", "/env/shared/key")
	if shared == nil {
		t.Fatal("no entry for /env/shared/key; the store's prefix should be applied")
	}
	if len(shared.UsedBy) != 2 {
		t.Errorf("/env/shared/key has %d uses, want 2", len(shared.UsedBy))
	}
	if !shared.Store.Resolved || shared.Store.Backend() != "aws ParameterStore us-east-2" {
		t.Errorf("store = %+v, want it resolved to aws ParameterStore us-east-2", shared.Store)
	}
	if shared.Store.String() != "SecretStore/app/aws-ssm" {
		t.Errorf("store name = %q", shared.Store.String())
	}

	token := findSecretEntry(entries, "prod/cluster", "/env/app/token")
	if token == nil {
		t.Fatal("no entry for /env/app/token")
	}
	if use := token.UsedBy[0]; use.Secret != "app-env" || use.SecretKey != "TOKEN" || use.Resource != "app/app-secrets" {
		t.Errorf("use = %+v", use)
	}

	// A target name left out defaults to the ExternalSecret's own name.
	if use := shared.UsedBy[1]; use.Secret != "other-secrets" && shared.UsedBy[0].Secret != "other-secrets" {
		t.Errorf("no use produces the Secret other-secrets: %+v", shared.UsedBy)
	}

	if findSecretEntry(entries, "prod/cluster", "/env/app/bundle") == nil {
		t.Error("no entry for the dataFrom.extract key")
	}
	certs := findSecretEntry(entries, "prod/cluster", "/env/app/certs")
	if certs == nil || certs.Find == nil || certs.Find.NameRegexp != ".*-cert$" {
		t.Errorf("dataFrom.find entry = %+v", certs)
	}

	// A store held only in the cluster is named as referenced, with no prefix to apply.
	cluster := findSecretEntry(entries, "prod/cluster", "/cluster/key")
	if cluster == nil {
		t.Fatal("no entry for /cluster/key")
	}
	if cluster.Store.Resolved || cluster.Store.String() != "ClusterSecretStore/cluster-store" {
		t.Errorf("store = %+v, want an unresolved ClusterSecretStore/cluster-store", cluster.Store)
	}
}

// The same key under two Targets is two secrets, and a store resolves only for
// configuration bound to the Target the store is bound to.
func TestBuildSecretEntriesPerTarget(t *testing.T) {
	prod, nonprod := uuid.New(), uuid.New()
	externalSecrets := []*secretSource{
		secretSourceFromYAML(t, "app-prod", "secrets", prod, "prod/cluster", testSecondExternalSecret),
		secretSourceFromYAML(t, "app-nonprod", "secrets", nonprod, "nonprod/cluster", testSecondExternalSecret),
		secretSourceFromYAML(t, "app-base", "secrets", uuid.Nil, "", testSecondExternalSecret),
	}
	stores := []*secretSource{
		secretSourceFromYAML(t, "app-prod", "store", prod, "prod/cluster", testSecretStore),
		secretSourceFromYAML(t, "app-base", "store", uuid.Nil, "", testSecretStore),
	}
	entries, _ := buildSecretEntries(secretInputs{ExternalSecrets: externalSecrets, Stores: stores})
	if len(entries) != 6 {
		t.Fatalf("got %d entries, want 6", len(entries))
	}
	if entries[0].Target != "" {
		t.Errorf("first entry has Target %q; configuration bound to no Target sorts first", entries[0].Target)
	}
	if findSecretEntry(entries, "prod/cluster", "/env/shared/key") == nil {
		t.Error("prod's store did not resolve")
	}
	if entry := findSecretEntry(entries, "nonprod/cluster", "/shared/key"); entry == nil || entry.Store.Resolved {
		t.Errorf("nonprod has no store in ConfigHub, so its key is unprefixed and unresolved: %+v", entry)
	}
	if findSecretEntry(entries, "", "/env/shared/key") == nil {
		t.Error("the base's store, in the same Space, did not resolve")
	}
}

const testAWSProviderClass = `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata:
  name: app-aws
  namespace: app
spec:
  provider: aws
  parameters:
    region: us-east-2
    objects: |
      - objectName: app/database
        objectType: secretsmanager
        jmesPath:
          - path: password
            objectAlias: db-password
      - objectName: /app/token
        objectType: ssmparameter
        objectAlias: token
      - objectName: arn:aws:secretsmanager:eu-west-1:111122223333:secret:shared-AbCdEf
  secretObjects:
    - secretName: app-env
      type: Opaque
      data:
        - objectName: db-password
          key: DB_PASSWORD
        - objectName: token
          key: TOKEN
`

const testVaultProviderClass = `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata:
  name: app-vault
  namespace: app
spec:
  provider: vault
  parameters:
    vaultAddress: https://vault.example.com:8200
    vaultNamespace: team-a
    roleName: app
    objects: |
      - objectName: db-password
        secretPath: secret/data/app/database
        secretKey: password
      - objectName: db-username
        secretPath: secret/data/app/database
        secretKey: username
`

const testAzureProviderClass = `
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata:
  name: app-azure
  namespace: app
spec:
  provider: azure
  parameters:
    keyvaultName: app
`

const testClassDeployment = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: app
  namespace: app
spec:
  template:
    spec:
      containers:
        - name: app
          image: app
      volumes:
        - name: config
          configMap:
            name: app
        - name: secrets
          csi:
            driver: secrets-store.csi.k8s.io
            readOnly: true
            volumeAttributes:
              secretProviderClass: app-aws
`

const testClassCronJob = `
apiVersion: batch/v1
kind: CronJob
metadata:
  name: report
  namespace: app
spec:
  jobTemplate:
    spec:
      template:
        spec:
          volumes:
            - name: secrets
              csi:
                driver: secrets-store.csi.k8s.io
                volumeAttributes:
                  secretProviderClass: app-aws
`

func TestBuildSecretEntriesFromProviderClasses(t *testing.T) {
	prod, nonprod := uuid.New(), uuid.New()
	entries, notes := buildSecretEntries(secretInputs{
		ProviderClasses: []*secretSource{
			secretSourceFromYAML(t, "app-prod", "classes", prod, "prod/cluster", testAWSProviderClass),
			secretSourceFromYAML(t, "app-prod", "classes", prod, "prod/cluster", testVaultProviderClass),
			secretSourceFromYAML(t, "app-prod", "classes", prod, "prod/cluster", testAzureProviderClass),
		},
		Workloads: []*secretSource{
			secretSourceFromYAML(t, "app-prod", "app", prod, "prod/cluster", testClassDeployment),
			secretSourceFromYAML(t, "app-prod", "app", prod, "prod/cluster", testClassCronJob),
			// The same names in another cluster mount another cluster's class.
			secretSourceFromYAML(t, "app-nonprod", "app", nonprod, "nonprod/cluster", testClassDeployment),
		},
	})

	// Three AWS keys and one Vault path; the two Vault keys are properties of one secret.
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	if len(notes) != 1 || notes[0] != `1 SecretProviderClass(es) left out: provider "azure" is not read yet` {
		t.Errorf("notes = %q", notes)
	}

	database := findSecretEntry(entries, "prod/cluster", "app/database")
	if database == nil {
		t.Fatal("no entry for app/database")
	}
	if database.Store.String() != "aws SecretsManager us-east-2" || !database.Store.Resolved {
		t.Errorf("store = %+v", database.Store)
	}
	// The whole secret is mounted, and its password field is copied into a Secret.
	if len(database.UsedBy) != 2 {
		t.Fatalf("app/database has %d uses, want 2: %+v", len(database.UsedBy), database.UsedBy)
	}
	field := database.UsedBy[1]
	if field.Property != "password" || field.Secret != "app-env" || field.SecretKey != "DB_PASSWORD" ||
		field.Resource != "app/app-aws" || field.Kind != kindSecretProviderClass {
		t.Errorf("use = %+v", field)
	}
	if got := field.MountedBy; len(got) != 2 || got[0] != "CronJob/app/report" || got[1] != "Deployment/app/app" {
		t.Errorf("MountedBy = %q", got)
	}

	token := findSecretEntry(entries, "prod/cluster", "/app/token")
	if token == nil || token.Store.Service != awsServiceParameterStore || token.UsedBy[0].SecretKey != "TOKEN" {
		t.Errorf("/app/token = %+v", token)
	}

	// An ARN says which service and region hold the key.
	shared := findSecretEntry(entries, "prod/cluster", "arn:aws:secretsmanager:eu-west-1:111122223333:secret:shared-AbCdEf")
	if shared == nil || shared.Store.Service != awsServiceSecretsManager || shared.Store.Region != "eu-west-1" {
		t.Errorf("ARN entry = %+v", shared)
	}

	vault := findSecretEntry(entries, "prod/cluster", "secret/data/app/database")
	if vault == nil {
		t.Fatal("no entry for the Vault path")
	}
	if vault.Store.String() != "vault https://vault.example.com:8200 team-a" {
		t.Errorf("store = %q", vault.Store.String())
	}
	if len(vault.UsedBy) != 2 || vault.UsedBy[0].Property != "password" || len(vault.UsedBy[0].MountedBy) != 0 {
		t.Errorf("uses = %+v", vault.UsedBy)
	}
}
