// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/google/uuid"
)

// ConfigHub holds no secrets and has no secret entity. What it holds is the
// configuration that names them: an External Secrets Operator ExternalSecret
// says which keys of which secret store become which Kubernetes Secret. The
// `cub secret` commands read those resources and present the keys they name as
// if secrets were entities of their own.

const (
	kindExternalSecret        = "ExternalSecret"
	kindClusterExternalSecret = "ClusterExternalSecret"
	kindSecretStore           = "SecretStore"
	kindClusterSecretStore    = "ClusterSecretStore"
)

// secretEntry is one secret: a key in a secret store, as the configuration
// bound to one Target names it. The same key named under two Targets is two
// entries, because each Target's cluster reaches its own store.
type secretEntry struct {
	// Key is the key in the store, with the store's prefix applied when the
	// store's configuration is known.
	Key string
	// Find is set for a dataFrom.find rule, which names every key under a path
	// rather than one key; Key is then the path.
	Find *secretFind `json:",omitempty"`
	// Store names the SecretStore or ClusterSecretStore the key is read from.
	Store secretStoreInfo
	// Target is the Target of the Units naming the key, as space/slug. It is
	// empty for configuration bound to no Target, such as a base.
	Target   string    `json:",omitempty"`
	TargetID uuid.UUID `json:",omitzero"`
	// UsedBy lists every place the key is named.
	UsedBy []secretUse
}

type secretFind struct {
	NameRegexp string `json:",omitempty"`
}

// secretStoreInfo identifies a store the way an ExternalSecret references it,
// with what the store's own configuration says when ConfigHub holds it. A
// SecretProviderClass references no store resource, so Kind and Name are empty
// for its keys and the remaining fields come from the class.
type secretStoreInfo struct {
	Kind      string `json:",omitempty"`
	Namespace string `json:",omitempty"`
	Name      string `json:",omitempty"`
	// Resolved reports whether the store's configuration was found in
	// ConfigHub. A store defined only in the cluster is not.
	Resolved bool
	Provider string `json:",omitempty"`
	Service  string `json:",omitempty"`
	Region   string `json:",omitempty"`
	Prefix   string `json:",omitempty"`
	// Address is the store's server, and StoreNamespace the namespace inside
	// it, for stores that have them (Vault).
	Address        string `json:",omitempty"`
	StoreNamespace string `json:",omitempty"`
}

// secretUse is one reference to a secret from a resource in a Unit: an
// ExternalSecret, a ClusterExternalSecret or a SecretProviderClass.
type secretUse struct {
	Space string
	Unit  string
	// Resource is the referencing resource, as namespace/name, and Kind its kind.
	Resource string
	Kind     string
	// Secret is the Kubernetes Secret the ExternalSecret produces, and
	// SecretKey the key in it that receives the value.
	Secret    string `json:",omitempty"`
	SecretKey string `json:",omitempty"`
	Property  string `json:",omitempty"`
	Version   string `json:",omitempty"`
	// MountedBy lists the workloads whose Pods mount a SecretProviderClass, as
	// Kind/namespace/name. The driver fetches the key only for those Pods.
	MountedBy []string `json:",omitempty"`
}

// secretSource is a resource read from a Unit, with the Target of the Unit.
type secretSource struct {
	*k8sResource
	TargetID uuid.UUID
}

// Minimal views of the External Secrets resources: only the fields read here
// are declared, so a field a newer version adds never breaks parsing.

type esoStoreRef struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type esoRemoteRef struct {
	Key      string `json:"key"`
	Property string `json:"property"`
	Version  string `json:"version"`
}

type esoSourceRef struct {
	StoreRef     *esoStoreRef    `json:"storeRef"`
	GeneratorRef json.RawMessage `json:"generatorRef"`
}

type esoExternalSecretSpec struct {
	SecretStoreRef esoStoreRef `json:"secretStoreRef"`
	Target         struct {
		Name string `json:"name"`
	} `json:"target"`
	Data []struct {
		SecretKey string        `json:"secretKey"`
		RemoteRef esoRemoteRef  `json:"remoteRef"`
		SourceRef *esoSourceRef `json:"sourceRef"`
	} `json:"data"`
	DataFrom []struct {
		Extract *esoRemoteRef `json:"extract"`
		Find    *struct {
			Path string `json:"path"`
			Name *struct {
				RegExp string `json:"regexp"`
			} `json:"name"`
		} `json:"find"`
		SourceRef *esoSourceRef `json:"sourceRef"`
	} `json:"dataFrom"`
}

type esoSecretStoreSpec struct {
	Provider map[string]json.RawMessage `json:"provider"`
}

// decodeSpec reads a field of a resource's configuration into a typed view.
// Configuration that does not fit the view is reported as absent: a resource
// this command cannot read contributes nothing, and the rest are still listed.
func decodeSpec(resource map[string]any, into any, path ...string) bool {
	var value any = resource
	for _, key := range path {
		object, ok := value.(map[string]any)
		if !ok {
			return false
		}
		value = object[key]
	}
	if value == nil {
		return false
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return false
	}
	return json.Unmarshal(encoded, into) == nil
}

// storeScope says which stores an ExternalSecret can reach: those in the same
// cluster. Configuration bound to a Target is scoped by it; configuration bound
// to none can only be matched to a store in its own Space.
type storeScope struct {
	TargetID uuid.UUID
	SpaceID  uuid.UUID
}

func scopeOf(source *secretSource) storeScope {
	if source.TargetID != uuid.Nil {
		return storeScope{TargetID: source.TargetID}
	}
	return storeScope{SpaceID: source.SpaceID}
}

type storeIdentity struct {
	scope     storeScope
	kind      string
	namespace string
	name      string
	// backend identifies a store no resource stands for.
	backend string
}

// indexSecretStores keys each store's configuration by how an ExternalSecret in
// the same cluster would reference it.
func indexSecretStores(stores []*secretSource) map[storeIdentity]secretStoreInfo {
	index := make(map[storeIdentity]secretStoreInfo, len(stores))
	for _, store := range stores {
		if store.Kind != kindSecretStore && store.Kind != kindClusterSecretStore {
			continue
		}
		info := secretStoreInfo{Kind: store.Kind, Name: store.Name, Resolved: true}
		if store.Kind == kindSecretStore {
			info.Namespace = store.Namespace
		}
		var spec esoSecretStoreSpec
		if decodeSpec(store.Resource, &spec, "spec") {
			describeProvider(&info, spec.Provider)
		}
		index[storeIdentity{scope: scopeOf(store), kind: info.Kind, namespace: info.Namespace, name: info.Name}] = info
	}
	return index
}

// describeProvider records what a store's provider block says about where its
// keys live. A store has exactly one provider; the fields beyond its name are
// read where providers commonly carry them.
func describeProvider(info *secretStoreInfo, providers map[string]json.RawMessage) {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	info.Provider = names[0]
	var common struct {
		Service string `json:"service"`
		Region  string `json:"region"`
		Prefix  string `json:"prefix"`
	}
	if json.Unmarshal(providers[info.Provider], &common) == nil {
		info.Service = common.Service
		info.Region = common.Region
		info.Prefix = common.Prefix
	}
}

// secretInputs are the resources the secrets are derived from.
type secretInputs struct {
	ExternalSecrets []*secretSource
	// Stores are the SecretStores and ClusterSecretStores the ExternalSecrets
	// could reference.
	Stores []*secretSource
	// ProviderClasses are SecretProviderClasses, and Workloads the resources
	// whose Pods mount one.
	ProviderClasses []*secretSource
	Workloads       []*secretSource
}

type entryIdentity struct {
	store storeIdentity
	key   string
	find  bool
	regex string
}

// secretEntrySet groups uses into secrets: one entry per Target, store and key.
type secretEntrySet struct {
	entries map[entryIdentity]*secretEntry
	ordered []*secretEntry
}

func (set *secretEntrySet) add(source *secretSource, store storeIdentity, info secretStoreInfo, key string, find *secretFind, use secretUse) {
	identity := entryIdentity{store: store, key: key, find: find != nil}
	if find != nil {
		identity.regex = find.NameRegexp
	}
	entry := set.entries[identity]
	if entry == nil {
		entry = &secretEntry{Key: key, Find: find, Store: info, Target: source.Target, TargetID: source.TargetID}
		set.entries[identity] = entry
		set.ordered = append(set.ordered, entry)
	}
	entry.UsedBy = append(entry.UsedBy, use)
}

// buildSecretEntries derives the secrets a set of resources names. Keys are
// grouped per Target and store, so a key several resources read is one entry
// with several uses. The notes say what was left out and why.
func buildSecretEntries(inputs secretInputs) ([]*secretEntry, []string) {
	set := &secretEntrySet{entries: map[entryIdentity]*secretEntry{}, ordered: []*secretEntry{}}
	set.addExternalSecrets(inputs.ExternalSecrets, inputs.Stores)
	notes := set.addSecretProviderClasses(inputs.ProviderClasses, inputs.Workloads)

	ordered := set.ordered
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Store.String() < b.Store.String()
	})
	return ordered, notes
}

// addExternalSecrets adds the keys the ExternalSecrets name to the set.
func (set *secretEntrySet) addExternalSecrets(externalSecrets, stores []*secretSource) {
	storeIndex := indexSecretStores(stores)

	for _, source := range externalSecrets {
		var spec esoExternalSecretSpec
		switch source.Kind {
		case kindExternalSecret:
			if !decodeSpec(source.Resource, &spec, "spec") {
				continue
			}
		case kindClusterExternalSecret:
			if !decodeSpec(source.Resource, &spec, "spec", "externalSecretSpec") {
				continue
			}
		default:
			continue
		}

		// A ClusterExternalSecret's namespaces are chosen by a selector when the
		// operator applies it, so a namespaced store it names has no namespace here.
		namespace := source.Namespace
		if source.Kind == kindClusterExternalSecret {
			namespace = ""
		}
		secretName := spec.Target.Name
		if secretName == "" {
			secretName = source.Name
		}
		use := secretUse{
			Space:    source.Space,
			Unit:     source.Unit,
			Resource: qualifiedName(source.k8sResource),
			Kind:     source.Kind,
			Secret:   secretName,
		}

		add := func(sourceRef *esoSourceRef, key string, find *secretFind, use secretUse) {
			if key == "" {
				return
			}
			ref := spec.SecretStoreRef
			if sourceRef != nil {
				if sourceRef.StoreRef == nil {
					// A generator makes the value; nothing is read from a store.
					return
				}
				ref = *sourceRef.StoreRef
			}
			if ref.Name == "" {
				return
			}
			if ref.Kind == "" {
				ref.Kind = kindSecretStore
			}
			identity := storeIdentity{scope: scopeOf(source), kind: ref.Kind, name: ref.Name}
			if ref.Kind == kindSecretStore {
				identity.namespace = namespace
			}
			info, found := storeIndex[identity]
			if !found {
				info = secretStoreInfo{Kind: identity.kind, Namespace: identity.namespace, Name: identity.name}
			}
			set.add(source, identity, info, info.Prefix+key, find, use)
		}

		for _, data := range spec.Data {
			dataUse := use
			dataUse.SecretKey = data.SecretKey
			dataUse.Property = data.RemoteRef.Property
			dataUse.Version = data.RemoteRef.Version
			add(data.SourceRef, data.RemoteRef.Key, nil, dataUse)
		}
		for _, from := range spec.DataFrom {
			switch {
			case from.Extract != nil:
				extractUse := use
				extractUse.Property = from.Extract.Property
				extractUse.Version = from.Extract.Version
				add(from.SourceRef, from.Extract.Key, nil, extractUse)
			case from.Find != nil:
				find := &secretFind{}
				if from.Find.Name != nil {
					find.NameRegexp = from.Find.Name.RegExp
				}
				add(from.SourceRef, from.Find.Path, find, use)
			}
		}
	}
}

// String names the store as an ExternalSecret references it. A store no resource
// stands for, as with a SecretProviderClass, is named by its backend.
func (s secretStoreInfo) String() string {
	if s.Name == "" {
		return s.Backend()
	}
	if s.Namespace == "" {
		return s.Kind + "/" + s.Name
	}
	return s.Kind + "/" + s.Namespace + "/" + s.Name
}

// Backend describes where the store keeps its keys, or is empty when the
// store's configuration is not in ConfigHub.
func (s secretStoreInfo) Backend() string {
	parts := []string{}
	for _, part := range []string{s.Provider, s.Service, s.Region, s.Address, s.StoreNamespace} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " ")
}

// usedByResources lists the distinct resources naming a secret.
func (e *secretEntry) usedByResources() []string {
	return distinctUses(e, func(use secretUse) string { return use.Resource })
}

// usedByUnits lists the distinct Units naming a secret, as space/unit.
func (e *secretEntry) usedByUnits() []string {
	return distinctUses(e, func(use secretUse) string { return prefixedSlug(use.Space, use.Unit) })
}

func distinctUses(e *secretEntry, name func(secretUse) string) []string {
	seen := map[string]bool{}
	names := []string{}
	for _, use := range e.UsedBy {
		if n := name(use); !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}
