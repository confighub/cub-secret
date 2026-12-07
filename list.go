// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

var (
	listScope     queryScope
	listOutput    string
	listNoHeaders bool
)

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List the secrets that configuration names",
	Long: `List the secrets named by configuration held in ConfigHub Units.

A secret here is a key in a secret store, as the configuration bound to one Target names it.
The resources read for this are External Secrets Operator ExternalSecrets and
ClusterExternalSecrets, and Secrets Store CSI Driver SecretProviderClasses for the aws and
vault providers. A SecretProviderClass of another provider is left out, with a note on stderr.

Each row shows the key, the store it is read from, the Target whose cluster reads it, and the
resources that use it. A key that several resources read is one row. The same key named under
two Targets is two rows, since each cluster reaches its own store. Configuration bound to no
Target, such as a base, is listed with an empty Target.

When the SecretStore or ClusterSecretStore is itself held in ConfigHub, bound to the same
Target, the row shows its backend, and its key prefix is applied to the key. A store defined
only in the cluster is shown by the name the ExternalSecret references.

A SecretProviderClass references no store resource, so its keys show the backend the class
itself gives as the store: the provider, with the service and region for aws, or the address
for vault. The driver fetches a class's keys only for Pods that mount it, so each use lists
the workloads bound to the same Target that do, in the serialized output.

This reads configuration only. It shows no secret values, and it does not say whether a key
exists in its store.

Filtering combines these scopes, all ANDed:

  --space / --target   where the resources naming the secrets live
  --namespace          the Kubernetes namespace of those resources
  --where              any condition on such a resource or the entities containing
                       it, with a prefix: Unit.Slug, Space.Labels.Environment,
                       Target.Slug
  --where-resource     a condition on the configuration of such a resource,
                       e.g. "spec.secretStoreRef.name = 'aws-ssm'" or
                       "spec.provider = 'vault'"

The filters select ExternalSecrets and SecretProviderClasses. The secrets listed are the keys
those name.

Output formats (-o): the default table, wide (adds Backend and Units), name (the keys, one per
line), json, yaml, and jq=<expression> applied to the json.

Each json entry has Key, Store, Target, and UsedBy. Store has Kind, Namespace and Name for a
store an ExternalSecret references, Resolved, and Provider, Service, Region, Prefix, Address
and StoreNamespace as far as ConfigHub knows them. UsedBy is a list of Space, Unit, Resource
and Kind (the ExternalSecret or SecretProviderClass naming the key), Secret (the Kubernetes
Secret produced, if any), SecretKey, Property, and MountedBy (the workloads mounting a
SecretProviderClass, as Kind/namespace/name). An entry with Find set is a dataFrom.find rule:
Key is a path, and every key under it matching Find.NameRegexp is read.

An empty result for a key means no resource in the selected scope names it. Search without
--space before concluding that a key is unused. A SecretProviderClass with an empty MountedBy
is mounted by no workload in ConfigHub, so nothing fetches its keys.`,
	Example: `  # Every secret named across the organization
  cub secret list

  # The secrets a space names
  cub secret list --space my-space

  # The secrets a cluster has to be able to read
  cub secret list --target prod/prod-cluster

  # The secrets of the production spaces
  cub secret list --where "Space.Labels.Environment = 'prod'"

  # The secrets one ExternalSecret reads
  cub secret list --space my-space --where "ResourceName = 'my-namespace/my-app-secrets'"

  # Where a key is used
  cub secret list -o jq='.[] | select(.Key == "/my-app/prod/api-token") | .UsedBy'

  # The Space and Unit of each use
  cub secret list --space my-space -o wide

  # The keys only, one per line
  cub secret list --target prod/prod-cluster -o name`,
	Args: cobra.NoArgs,
	RunE: runList,
}

func init() {
	flags := listCmd.Flags()
	flags.StringVar(&listScope.Space, "space", "*", "the Space to read, or * for every Space")
	flags.StringArrayVar(&listScope.Targets, "target", nil, "a Target, as space/target, whose configuration to read; repeatable")
	flags.StringVarP(&listScope.Namespace, "namespace", "n", "", "the Kubernetes namespace of the resources naming secrets")
	flags.StringVar(&listScope.Where, "where", "", "a condition on the resources naming secrets or the entities containing them")
	flags.StringVar(&listScope.WhereResource, "where-resource", "", "a condition on the configuration of the resources naming secrets")
	flags.StringVarP(&listOutput, "output", "o", "", "output format: wide, name, json, yaml or jq=<expression>")
	flags.BoolVar(&listNoHeaders, "no-headers", false, "leave the header row out of the table")
	rootCmd.AddCommand(listCmd)
}

func runList(cmd *cobra.Command, _ []string) error {
	render, err := entryRenderer(listOutput, listNoHeaders)
	if err != nil {
		return err
	}
	client, err := newInventoryClient(cmd.Context())
	if err != nil {
		return err
	}
	inputs, err := client.inputs(listScope)
	if err != nil {
		return err
	}
	entries, notes := buildSecretEntries(inputs)
	for _, note := range notes {
		fmt.Fprintln(os.Stderr, "Note: "+note)
	}
	return render(os.Stdout, entries)
}

// entryRenderer returns how the -o value prints the entries. It is chosen
// before anything is read, so a format that is not offered fails at once.
func entryRenderer(output string, noHeaders bool) (func(io.Writer, []*secretEntry) error, error) {
	switch {
	case output == "" || output == "wide":
		return func(out io.Writer, entries []*secretEntry) error {
			return writeTable(out, entries, output == "wide", noHeaders)
		}, nil
	case output == "name":
		return func(out io.Writer, entries []*secretEntry) error {
			for _, entry := range entries {
				fmt.Fprintln(out, entry.Key)
			}
			return nil
		}, nil
	case output == "json":
		return func(out io.Writer, entries []*secretEntry) error {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			return encoder.Encode(entries)
		}, nil
	case output == "yaml":
		return func(out io.Writer, entries []*secretEntry) error {
			encoded, err := yaml.Marshal(entries)
			if err != nil {
				return err
			}
			_, err = out.Write(encoded)
			return err
		}, nil
	case strings.HasPrefix(output, "jq="):
		query, err := gojq.Parse(strings.TrimPrefix(output, "jq="))
		if err != nil {
			return nil, fmt.Errorf("-o jq: %w", err)
		}
		return func(out io.Writer, entries []*secretEntry) error { return writeJQ(out, query, entries) }, nil
	}
	return nil, fmt.Errorf("output format %q is not supported; use wide, name, json, yaml or jq=<expression>", output)
}

// writeJQ applies a jq query to the entries, or the keys, as their json form. A string
// result is printed bare, as jq -r does, and anything else as compact json.
func writeJQ(out io.Writer, query *gojq.Query, entries any) error {
	encoded, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	var input any
	if err := json.Unmarshal(encoded, &input); err != nil {
		return err
	}
	results := query.Run(input)
	for {
		value, more := results.Next()
		if !more {
			return nil
		}
		if err, isError := value.(error); isError {
			return fmt.Errorf("-o jq: %w", err)
		}
		if text, isString := value.(string); isString {
			fmt.Fprintln(out, text)
			continue
		}
		line, err := json.Marshal(value)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, string(line))
	}
}

func writeTable(out io.Writer, entries []*secretEntry, wide, noHeaders bool) error {
	table := tabwriter.NewWriter(out, 0, 0, 4, ' ', 0)
	headers := []string{"KEY", "STORE", "TARGET", "USED BY"}
	if wide {
		headers = append(headers, "BACKEND", "UNITS")
	}
	if !noHeaders {
		fmt.Fprintln(table, strings.Join(headers, "\t"))
	}
	for _, entry := range entries {
		key := entry.Key
		if entry.Find != nil {
			key = strings.TrimRight(key, "/") + "/*"
			if entry.Find.NameRegexp != "" {
				key += " ~ " + entry.Find.NameRegexp
			}
		}
		row := []string{key, entry.Store.String(), entry.Target, strings.Join(entry.usedByResources(), ", ")}
		if wide {
			row = append(row, entry.Store.Backend(), strings.Join(entry.usedByUnits(), ", "))
		}
		fmt.Fprintln(table, strings.Join(row, "\t"))
	}
	return table.Flush()
}
