// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

// The Secrets Store CSI Driver is the second way configuration names secrets.
// A SecretProviderClass lists keys of a store, and Pods that mount the class as
// a volume receive the values as files. No resource stands for the store: the
// class's provider and parameters say where the keys live. The key list is a
// YAML document held in one string parameter, in a form each provider defines.

const (
	kindSecretProviderClass = "SecretProviderClass"
	secretsStoreCSIDriver   = "secrets-store.csi.k8s.io"

	// secretProviderClassType selects the kind in any version of its API group.
	secretProviderClassType = "secrets-store.csi.x-k8s.io/" + kindSecretProviderClass
)

type csiSecretProviderClassSpec struct {
	Provider      string            `json:"provider"`
	Parameters    map[string]string `json:"parameters"`
	SecretObjects []struct {
		SecretName string `json:"secretName"`
		Data       []struct {
			ObjectName string `json:"objectName"`
			Key        string `json:"key"`
		} `json:"data"`
	} `json:"secretObjects"`
}

// csiObject is one key a SecretProviderClass names, in a form common to the
// providers read here.
type csiObject struct {
	key      string
	service  string
	region   string
	property string
	version  string
	// file is the name the value is mounted under, which is also the name a
	// secretObjects entry uses to copy it into a Kubernetes Secret.
	file string
}

// csiAWSObject is an entry of the AWS provider's objects parameter.
type csiAWSObject struct {
	ObjectName         string `json:"objectName"`
	ObjectType         string `json:"objectType"`
	ObjectAlias        string `json:"objectAlias"`
	ObjectVersion      string `json:"objectVersion"`
	ObjectVersionLabel string `json:"objectVersionLabel"`
	JMESPath           []struct {
		Path        string `json:"path"`
		ObjectAlias string `json:"objectAlias"`
	} `json:"jmesPath"`
}

// csiVaultObject is an entry of the Vault provider's objects parameter.
type csiVaultObject struct {
	ObjectName string `json:"objectName"`
	SecretPath string `json:"secretPath"`
	SecretKey  string `json:"secretKey"`
}

const (
	awsServiceSecretsManager = "SecretsManager"
	awsServiceParameterStore = "ParameterStore"
)

// awsObjects reads the AWS provider's key list. An object is a Secrets Manager
// secret or a Parameter Store parameter, named by objectType or by an ARN. Each
// jmesPath entry mounts one field of the value as a file of its own.
func awsObjects(document, region string) ([]csiObject, error) {
	var listed []csiAWSObject
	if err := yaml.Unmarshal([]byte(document), &listed); err != nil {
		return nil, err
	}
	objects := []csiObject{}
	for _, entry := range listed {
		if entry.ObjectName == "" {
			continue
		}
		object := csiObject{key: entry.ObjectName, region: region, file: entry.ObjectAlias}
		if object.file == "" {
			object.file = entry.ObjectName
		}
		object.version = entry.ObjectVersion
		if object.version == "" {
			object.version = entry.ObjectVersionLabel
		}
		switch strings.ToLower(entry.ObjectType) {
		case "secretsmanager":
			object.service = awsServiceSecretsManager
		case "ssmparameter":
			object.service = awsServiceParameterStore
		}
		// arn:<partition>:<service>:<region>:<account>:<resource>
		if arn := strings.SplitN(entry.ObjectName, ":", 6); len(arn) == 6 && arn[0] == "arn" {
			switch arn[2] {
			case "secretsmanager":
				object.service = awsServiceSecretsManager
			case "ssm":
				object.service = awsServiceParameterStore
			}
			if arn[3] != "" {
				object.region = arn[3]
			}
		}
		objects = append(objects, object)
		for _, field := range entry.JMESPath {
			if field.Path == "" {
				continue
			}
			fieldObject := object
			fieldObject.property = field.Path
			fieldObject.file = field.ObjectAlias
			objects = append(objects, fieldObject)
		}
	}
	return objects, nil
}

// vaultObjects reads the Vault provider's key list: a path in Vault and,
// usually, one key of the secret found there.
func vaultObjects(document string) ([]csiObject, error) {
	var listed []csiVaultObject
	if err := yaml.Unmarshal([]byte(document), &listed); err != nil {
		return nil, err
	}
	objects := []csiObject{}
	for _, entry := range listed {
		if entry.SecretPath == "" {
			continue
		}
		objects = append(objects, csiObject{key: entry.SecretPath, property: entry.SecretKey, file: entry.ObjectName})
	}
	return objects, nil
}

// addSecretProviderClasses adds the keys the classes name to the set. workloads
// are the resources with a Pod template that mounts a class; they are recorded
// on each use, because the driver fetches a class's keys only for a Pod that
// mounts it. It returns a note for each class it could not read.
func (set *secretEntrySet) addSecretProviderClasses(classes, workloads []*secretSource) []string {
	mounts := indexClassMounts(workloads)
	unread := map[string]int{}

	for _, source := range classes {
		if source.Kind != kindSecretProviderClass {
			continue
		}
		var spec csiSecretProviderClassSpec
		if !decodeSpec(source.Resource, &spec, "spec") {
			continue
		}

		info := secretStoreInfo{Resolved: true, Provider: spec.Provider}
		var objects []csiObject
		var err error
		switch spec.Provider {
		case "aws":
			objects, err = awsObjects(spec.Parameters["objects"], spec.Parameters["region"])
		case "vault":
			info.Address = spec.Parameters["vaultAddress"]
			info.StoreNamespace = spec.Parameters["vaultNamespace"]
			objects, err = vaultObjects(spec.Parameters["objects"])
		default:
			unread[fmt.Sprintf("provider %q is not read yet", spec.Provider)]++
			continue
		}
		if err != nil {
			unread["the objects parameter is not a valid list"]++
			continue
		}

		// The Kubernetes Secrets the class copies values into, by mounted file name.
		type copied struct{ secret, key string }
		copies := map[string][]copied{}
		for _, secretObject := range spec.SecretObjects {
			for _, data := range secretObject.Data {
				copies[data.ObjectName] = append(copies[data.ObjectName], copied{secretObject.SecretName, data.Key})
			}
		}

		for _, object := range objects {
			objectInfo := info
			objectInfo.Service = object.service
			objectInfo.Region = object.region
			identity := storeIdentity{scope: scopeOf(source), backend: objectInfo.Backend()}
			use := secretUse{
				Space:     source.Space,
				Unit:      source.Unit,
				Resource:  qualifiedName(source.k8sResource),
				Kind:      source.Kind,
				Property:  object.property,
				Version:   object.version,
				MountedBy: mounts[classMount{scope: scopeOf(source), namespace: source.Namespace, class: source.Name}],
			}
			if len(copies[object.file]) == 0 {
				set.add(source, identity, objectInfo, object.key, nil, use)
				continue
			}
			for _, copy := range copies[object.file] {
				copyUse := use
				copyUse.Secret = copy.secret
				copyUse.SecretKey = copy.key
				set.add(source, identity, objectInfo, object.key, nil, copyUse)
			}
		}
	}

	notes := make([]string, 0, len(unread))
	for reason, count := range unread {
		notes = append(notes, fmt.Sprintf("%d SecretProviderClass(es) left out: %s", count, reason))
	}
	sort.Strings(notes)
	return notes
}

// classMount identifies a SecretProviderClass the way a Pod's volume names it:
// by name, in the Pod's own namespace and cluster.
type classMount struct {
	scope     storeScope
	namespace string
	class     string
}

// podVolumePaths are where a resource with a Pod template keeps its volumes: a
// Pod, a workload with a template (Deployment, StatefulSet, DaemonSet, Job, and
// custom kinds shaped like them), and a CronJob.
var podVolumePaths = [][]string{
	{"spec", "volumes"},
	{"spec", "template", "spec", "volumes"},
	{"spec", "jobTemplate", "spec", "template", "spec", "volumes"},
}

// indexClassMounts lists, for each SecretProviderClass, the workloads that
// mount it, as Kind/namespace/name.
func indexClassMounts(workloads []*secretSource) map[classMount][]string {
	type podVolume struct {
		CSI *struct {
			Driver           string            `json:"driver"`
			VolumeAttributes map[string]string `json:"volumeAttributes"`
		} `json:"csi"`
	}
	mounts := map[classMount][]string{}
	for _, workload := range workloads {
		name := workload.Kind + "/" + qualifiedName(workload.k8sResource)
		seen := map[string]bool{}
		for _, path := range podVolumePaths {
			var volumes []podVolume
			if !decodeSpec(workload.Resource, &volumes, path...) {
				continue
			}
			for _, volume := range volumes {
				if volume.CSI == nil || volume.CSI.Driver != secretsStoreCSIDriver {
					continue
				}
				class := volume.CSI.VolumeAttributes["secretProviderClass"]
				if class == "" || seen[class] {
					continue
				}
				seen[class] = true
				mount := classMount{scope: scopeOf(workload), namespace: workload.Namespace, class: class}
				mounts[mount] = append(mounts[mount], name)
			}
		}
	}
	for _, names := range mounts {
		sort.Strings(names)
	}
	return mounts
}
