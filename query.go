// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	"github.com/confighub/sdk/core/cubapi"
	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"sigs.k8s.io/yaml"
)

// The scopes below are those of `cub k8s get`, so that a secret is selected the
// way any other resource is. cub keeps that query code in its own command
// package, so this is a second implementation of it against the same API.

const toolchainKubernetesYAML = "Kubernetes/YAML"

// secretResourceTypes selects the resources that name secrets, in any version
// of their API groups.
const secretResourceTypes = "ResourceType ~ '^(external-secrets.io/[^/]+/(ExternalSecret|ClusterExternalSecret)" +
	"|secrets-store.csi.x-k8s.io/[^/]+/SecretProviderClass)$'"

// k8sResource is one Kubernetes resource found in a Unit, joined with the
// ConfigHub metadata that says where it lives.
type k8sResource struct {
	Space     string
	Unit      string
	Target    string
	Namespace string
	Name      string
	Kind      string
	SpaceID   uuid.UUID
	UnitID    uuid.UUID
	// Resource is the resource's configuration.
	Resource map[string]any
}

// queryScope is what the scope flags say.
type queryScope struct {
	Space         string
	Targets       []string
	Namespace     string
	Where         string
	WhereResource string
}

type inventoryClient struct {
	ctx    context.Context
	client *cubapi.Client
	// spaces maps Space IDs to slugs, loaded once.
	spaces map[uuid.UUID]string
}

func newInventoryClient(ctx context.Context) (*inventoryClient, error) {
	client, err := cubapi.NewClientFromEnvironment(ctx, cubapi.ClientOptions{UserAgent: "cub-secret/" + version})
	if err != nil {
		return nil, fmt.Errorf("%w\nRun this as a cub plugin (cub secret ...), after cub auth login", err)
	}
	return &inventoryClient{ctx: ctx, client: client}, nil
}

func (c *inventoryClient) spaceSlugs() (map[uuid.UUID]string, error) {
	if c.spaces != nil {
		return c.spaces, nil
	}
	spaces, err := cubapi.ListSpaces(c.ctx, c.client, cubapi.Where{}, cubapi.ListOpts{Select: "SpaceID,Slug"})
	if err != nil {
		return nil, err
	}
	c.spaces = make(map[uuid.UUID]string, len(spaces))
	for _, space := range spaces {
		if space.Space != nil {
			c.spaces[uuid.UUID(space.Space.SpaceID)] = space.Space.Slug
		}
	}
	return c.spaces, nil
}

func (c *inventoryClient) spaceID(slug string) (uuid.UUID, error) {
	slugs, err := c.spaceSlugs()
	if err != nil {
		return uuid.Nil, err
	}
	for id, candidate := range slugs {
		if candidate == slug {
			return id, nil
		}
	}
	return uuid.Nil, fmt.Errorf("space %q not found", slug)
}

// targetID resolves a Target named as space-slug/target-slug.
func (c *inventoryClient) targetID(name string) (uuid.UUID, error) {
	spaceSlug, targetSlug, found := strings.Cut(name, "/")
	if !found || spaceSlug == "" || targetSlug == "" {
		return uuid.Nil, fmt.Errorf("--target %q: name the Target as space/target", name)
	}
	spaceID, err := c.spaceID(spaceSlug)
	if err != nil {
		return uuid.Nil, err
	}
	targets, err := cubapi.ListTargets(c.ctx, c.client,
		cubapi.Where{}.SpaceID(goclientnew.UUID(spaceID)).Slug(targetSlug), cubapi.ListOpts{Select: "TargetID,SpaceID,Slug"})
	if err != nil {
		return uuid.Nil, err
	}
	if len(targets) == 0 || targets[0].Target == nil {
		return uuid.Nil, fmt.Errorf("target %q not found", name)
	}
	return uuid.UUID(targets[0].Target.TargetID), nil
}

// scopeWhere builds the Resource filter the scope flags describe.
func (c *inventoryClient) scopeWhere(scope queryScope) (cubapi.Where, error) {
	where := cubapi.NewWhere(fmt.Sprintf("ToolchainType = '%s'", toolchainKubernetesYAML)).And(secretResourceTypes)

	if scope.Space != "" && scope.Space != "*" {
		spaceID, err := c.spaceID(scope.Space)
		if err != nil {
			return where, err
		}
		where = where.SpaceID(goclientnew.UUID(spaceID))
	}
	if len(scope.Targets) > 0 {
		ids := make([]string, 0, len(scope.Targets))
		for _, name := range scope.Targets {
			id, err := c.targetID(name)
			if err != nil {
				return where, err
			}
			ids = append(ids, "'"+id.String()+"'")
		}
		where = where.And("TargetID IN (" + strings.Join(ids, ", ") + ")")
	}
	// --where goes to the server as written. Attributes of the containing Unit,
	// Space and Target are addressable with a prefix.
	if scope.Where != "" {
		where = where.And(scope.Where)
	}
	if scope.Namespace != "" {
		where = where.And("ResourceName LIKE '" + scope.Namespace + "/%'")
	}
	if scope.WhereResource != "" {
		clause, err := whereResourceClause(scope.WhereResource)
		if err != nil {
			return where, err
		}
		where = where.And(clause)
	}
	return where, nil
}

// whereResourceClause rewrites a --where-resource expression against the
// Resource entity: a path into the resource's configuration becomes a Data.
// path, which the server evaluates.
func whereResourceClause(expression string) (string, error) {
	parsed, err := api.ParseAndValidateWhereResource(expression)
	if err != nil {
		return "", err
	}
	clauses := make([]string, 0, len(parsed))
	for _, expr := range parsed {
		path := expr.Path
		if expr.IsSplitPath {
			path = expr.VisitorPath + ".|" + expr.SubPath
		}
		if strings.HasPrefix(path, "ConfigHub.") {
			column := strings.TrimPrefix(path, "ConfigHub.")
			if column != "ResourceName" && column != "ResourceType" {
				return "", fmt.Errorf("--where-resource path %s is not supported; "+
					"use ConfigHub.ResourceName or ConfigHub.ResourceType", path)
			}
			path = column
		} else {
			path = "Data." + path
		}
		clause := path + " " + expr.Operator
		if !expr.IsNullTest() {
			clause += " " + expr.Literal
		}
		clauses = append(clauses, clause)
	}
	return strings.Join(clauses, " AND "), nil
}

// list reads the resources matching a filter, with their configuration, and
// joins each with the Target of its Unit.
func (c *inventoryClient) list(where cubapi.Where, namespace string) ([]*secretSource, error) {
	withBody := true
	extended, err := cubapi.ListResources(c.ctx, c.client, where, cubapi.ListOpts{},
		func(params *goclientnew.ListAllResourcesParams) { params.RawData = &withBody })
	if err != nil {
		return nil, err
	}
	resources := make([]*k8sResource, 0, len(extended))
	for _, er := range extended {
		if er.Resource == nil {
			continue
		}
		resource, err := newK8sResource(er)
		if err != nil {
			return nil, err
		}
		// The LIKE on ResourceName treats _ in a namespace as a wildcard, so match again.
		if namespace != "" && resource.Namespace != namespace {
			continue
		}
		resources = append(resources, resource)
	}
	// The server returns resources in no order that is kept between requests, and
	// the order of the uses of a secret follows the order of the resources.
	sort.SliceStable(resources, func(i, j int) bool {
		a, b := resources[i], resources[j]
		if a.Space != b.Space {
			return a.Space < b.Space
		}
		if a.Unit != b.Unit {
			return a.Unit < b.Unit
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return qualifiedName(a) < qualifiedName(b)
	})
	return c.withTargets(resources)
}

func newK8sResource(er *goclientnew.ExtendedResource) (*k8sResource, error) {
	entity := er.Resource
	resource := &k8sResource{
		Space:   entity.SpaceSlug,
		Unit:    entity.UnitSlug,
		SpaceID: uuid.UUID(entity.SpaceID),
		UnitID:  uuid.UUID(entity.UnitID),
	}
	if index := strings.LastIndex(entity.ResourceType, "/"); index >= 0 {
		resource.Kind = entity.ResourceType[index+1:]
	}
	// A Kubernetes ResourceName is <namespace>/<name>, with an empty namespace
	// for a cluster-scoped resource.
	resource.Namespace, resource.Name, _ = strings.Cut(entity.ResourceName, "/")
	if er.RawData == "" {
		return resource, nil
	}
	// RawData is declared as a byte-format string, so it arrives base64-encoded.
	body, err := base64.StdEncoding.DecodeString(er.RawData)
	if err != nil {
		return nil, fmt.Errorf("failed to decode the configuration of %s %s: %w", entity.ResourceType, entity.ResourceName, err)
	}
	if err := yaml.Unmarshal(body, &resource.Resource); err != nil {
		return nil, fmt.Errorf("failed to parse %s %s in unit %s: %w", entity.ResourceType, entity.ResourceName, resource.Unit, err)
	}
	return resource, nil
}

// withTargets joins each resource with the Target of its Unit, which is what
// decides the cluster, and so the stores, the resource belongs to.
func (c *inventoryClient) withTargets(resources []*k8sResource) ([]*secretSource, error) {
	sources := make([]*secretSource, 0, len(resources))
	unitIDs := []goclientnew.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, resource := range resources {
		sources = append(sources, &secretSource{k8sResource: resource})
		if resource.UnitID != uuid.Nil && !seen[resource.UnitID] {
			seen[resource.UnitID] = true
			unitIDs = append(unitIDs, goclientnew.UUID(resource.UnitID))
		}
	}
	if len(unitIDs) == 0 {
		return sources, nil
	}

	units, err := cubapi.ListUnits(c.ctx, c.client, cubapi.Where{}.In("UnitID", unitIDs),
		cubapi.ListOpts{Select: "UnitID,SpaceID,Slug,TargetID"})
	if err != nil {
		return nil, err
	}
	unitTargets := map[uuid.UUID]uuid.UUID{}
	targetIDs := []goclientnew.UUID{}
	seenTargets := map[uuid.UUID]bool{}
	for _, unit := range units {
		if unit.Unit == nil || unit.Unit.TargetID == nil {
			continue
		}
		targetID := uuid.UUID(*unit.Unit.TargetID)
		if targetID == uuid.Nil {
			continue
		}
		unitTargets[uuid.UUID(unit.Unit.UnitID)] = targetID
		if !seenTargets[targetID] {
			seenTargets[targetID] = true
			targetIDs = append(targetIDs, goclientnew.UUID(targetID))
		}
	}
	if len(targetIDs) == 0 {
		return sources, nil
	}

	// A Target usually lives in a Space other than the Units bound to it, so its
	// own Space is resolved for the space/target name.
	targets, err := cubapi.ListTargets(c.ctx, c.client, cubapi.Where{}.In("TargetID", targetIDs),
		cubapi.ListOpts{Select: "TargetID,SpaceID,Slug"})
	if err != nil {
		return nil, err
	}
	spaceSlugs, err := c.spaceSlugs()
	if err != nil {
		return nil, err
	}
	targetNames := map[uuid.UUID]string{}
	for _, target := range targets {
		if target.Target != nil {
			targetNames[uuid.UUID(target.Target.TargetID)] =
				prefixedSlug(spaceSlugs[uuid.UUID(target.Target.SpaceID)], target.Target.Slug)
		}
	}
	for _, source := range sources {
		source.TargetID = unitTargets[source.UnitID]
		source.Target = targetNames[source.TargetID]
	}
	return sources, nil
}

// listBeside reads the resources matching a condition that the given sources
// could reference or be referenced by: those bound to the same Targets, and,
// for sources bound to no Target, those in the same Spaces. The scope flags are
// not applied, because they select the resources naming secrets, and a store or
// a workload usually lives in another Unit and often in another Space.
func (c *inventoryClient) listBeside(sources []*secretSource, condition string) ([]*secretSource, error) {
	targetIDs := []string{}
	spaceIDs := []goclientnew.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, source := range sources {
		id := source.TargetID
		if id == uuid.Nil {
			id = source.SpaceID
		}
		if id == uuid.Nil || seen[id] {
			continue
		}
		seen[id] = true
		if source.TargetID != uuid.Nil {
			targetIDs = append(targetIDs, "'"+id.String()+"'")
		} else {
			spaceIDs = append(spaceIDs, goclientnew.UUID(id))
		}
	}

	base := cubapi.NewWhere(fmt.Sprintf("ToolchainType = '%s'", toolchainKubernetesYAML)).And(condition)
	found := []*secretSource{}
	if len(targetIDs) > 0 {
		beside, err := c.list(base.And("TargetID IN ("+strings.Join(targetIDs, ", ")+")"), "")
		if err != nil {
			return nil, err
		}
		found = append(found, beside...)
	}
	if len(spaceIDs) > 0 {
		beside, err := c.list(base.In("SpaceID", spaceIDs), "")
		if err != nil {
			return nil, err
		}
		found = append(found, beside...)
	}
	return found, nil
}

// inputs reads everything the inventory is derived from.
func (c *inventoryClient) inputs(scope queryScope) (secretInputs, error) {
	inputs := secretInputs{}
	where, err := c.scopeWhere(scope)
	if err != nil {
		return inputs, err
	}
	sources, err := c.list(where, scope.Namespace)
	if err != nil {
		return inputs, err
	}
	for _, source := range sources {
		if source.Kind == kindSecretProviderClass {
			inputs.ProviderClasses = append(inputs.ProviderClasses, source)
		} else {
			inputs.ExternalSecrets = append(inputs.ExternalSecrets, source)
		}
	}

	inputs.Stores, err = c.listBeside(inputs.ExternalSecrets, "ResourceType LIKE 'external-secrets.io/%SecretStore'")
	if err != nil {
		return inputs, err
	}
	// The condition is on the volume, so any kind with a Pod template is found,
	// custom ones included.
	for _, path := range podVolumePaths {
		condition, err := whereResourceClause(
			fmt.Sprintf("%s.*.csi.driver = '%s'", strings.Join(path, "."), secretsStoreCSIDriver))
		if err != nil {
			return inputs, err
		}
		workloads, err := c.listBeside(inputs.ProviderClasses, condition)
		if err != nil {
			return inputs, err
		}
		inputs.Workloads = append(inputs.Workloads, workloads...)
	}
	return inputs, nil
}

func qualifiedName(resource *k8sResource) string {
	if resource.Namespace == "" {
		return resource.Name
	}
	return resource.Namespace + "/" + resource.Name
}

func prefixedSlug(space, slug string) string {
	if space == "" {
		return slug
	}
	return space + "/" + slug
}
