// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Command cub-secret is the `cub secret` plugin: it presents the secrets that
// configuration in ConfigHub names as if they were entities. See
// docs/design.md.
package main

import (
	"fmt"
	"os"

	"github.com/confighub/sdk/core/plugin"
	"github.com/spf13/cobra"
)

// version is set at build time.
var version = "dev"

var rootCmd = &cobra.Command{
	Use:   "secret",
	Short: "Secret commands",
	Long: `The secret subcommands work with the secrets that configuration in ConfigHub names.

ConfigHub stores no secret values and has no secret entity. Configuration names its secrets
through resources that say which keys of which secret store a cluster should fetch. These
commands read those resources from Units and present each key as a secret: where it is kept,
which Target's cluster reads it, and what uses it.

Two kinds of resource are read. An External Secrets Operator ExternalSecret says which keys of
which secret store become which Kubernetes Secret, and the operator in the cluster fetches the
values. A Secrets Store CSI Driver SecretProviderClass says which keys the Pods mounting it
receive as files; the aws and vault providers are read.`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

func main() {
	manifest := plugin.Manifest{
		Name:    "secret",
		Version: version,
		Commands: []plugin.Command{{
			Name:    "secret",
			Summary: "The secrets that configuration names",
		}},
	}
	if handled, err := plugin.HandleHook(manifest); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	rootCmd.Version = version
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error: "+err.Error())
		os.Exit(1)
	}
}
