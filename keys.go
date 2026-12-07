// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
)

// `cub secret keys` shows what a secret store holds, where `cub secret list` shows what
// configuration names. ConfigHub cannot see into a store, so the answer comes from secretsbot,
// the bot in the cluster: the command runs its secrets.list command and presents the result,
// beside what the configuration released to the cluster's Target says about each key.

const (
	// commandSecretsList is the secretsbot command that names a store's keys.
	commandSecretsList = "secrets.list"
)

var keysArgs struct {
	target    string
	channel   string
	prefix    string
	output    string
	noHeaders bool
	timeout   time.Duration
}

var keysCmd = &cobra.Command{
	Use:   "keys",
	Short: "List the keys a secret store holds",
	Long: `List the keys a cluster's secret store holds, with what uses each one.

ConfigHub cannot see into a secret store. secretsbot, a bot running in the cluster, can: this
command runs the bot's secrets.list command on its Channel and presents the answer. The bot
returns key names and never a value, and lists only under the prefixes its operator allows.

--target names the cluster. The bot's Channel is the one in the Target's Space that declares
secrets.list, unless --channel names another. With --target, each key is shown with the resources that name it
in the configuration released to that Target, and a key nothing names is shown with "-": it is
in the store, and no ExternalSecret or SecretProviderClass on that Target reads it. Something
outside ConfigHub may still use it.

Running the command takes Use on the bot's Channel.`,
	Example: `  # What the store of a cluster holds, and what uses each key
  cub secret keys --target prod/prod-cluster

  # Only the keys under a prefix
  cub secret keys --target prod/prod-cluster --prefix /my-app/prod

  # The keys nothing in the cluster's configuration names
  cub secret keys --target prod/prod-cluster -o jq='.[] | select(.UsedBy | length == 0) | .Key'

  # Ask a bot on a Channel directly, with no configuration beside the keys
  cub secret keys --channel prod/secretsbot -o name`,
	Args: cobra.NoArgs,
	RunE: runKeys,
}

func init() {
	flags := keysCmd.Flags()
	flags.StringVar(&keysArgs.target, "target", "", "the Target, as space/target, whose cluster's store to list")
	flags.StringVar(&keysArgs.channel, "channel", "", "the bot's Channel, as space/channel (default: the one in the Target's Space that declares secrets.list)")
	flags.StringVar(&keysArgs.prefix, "prefix", "", "list only the keys under this prefix, such as /my-app/prod")
	flags.StringVarP(&keysArgs.output, "output", "o", "", "output format: wide, name, json or jq=<expression>")
	flags.BoolVar(&keysArgs.noHeaders, "no-headers", false, "leave the header row out of the table")
	flags.DurationVar(&keysArgs.timeout, "timeout", 60*time.Second, "how long to wait for the bot's answer")
	rootCmd.AddCommand(keysCmd)
}

// storeKey is one key the store holds, with the uses configuration makes of it.
type storeKey struct {
	Key    string
	UsedBy []secretUse
}

// storeListing is what the bot answered.
type storeListing struct {
	Store     string   `json:"store"`
	Prefixes  []string `json:"prefixes"`
	Keys      []string `json:"keys"`
	Count     int      `json:"count"`
	Truncated bool     `json:"truncated"`
}

func runKeys(cmd *cobra.Command, _ []string) error {
	if keysArgs.target == "" && keysArgs.channel == "" {
		return fmt.Errorf("name the cluster with --target space/target, or the bot's Channel with --channel space/channel")
	}
	render, err := keyRenderer(keysArgs.output, keysArgs.noHeaders, keysArgs.target != "")
	if err != nil {
		return err
	}
	client, err := newInventoryClient(cmd.Context())
	if err != nil {
		return err
	}
	channel := keysArgs.channel
	if channel == "" {
		if channel, err = client.botChannel(keysArgs.target); err != nil {
			return err
		}
	}
	listing, err := client.storeListing(channel, keysArgs.prefix, keysArgs.timeout)
	if err != nil {
		return err
	}
	var entries []*secretEntry
	if keysArgs.target != "" {
		inputs, err := client.inputs(queryScope{Space: "*", Targets: []string{keysArgs.target}})
		if err != nil {
			return err
		}
		var notes []string
		entries, notes = buildSecretEntries(inputs)
		for _, note := range notes {
			fmt.Fprintln(os.Stderr, "Note: "+note)
		}
	}
	fmt.Fprintln(os.Stderr, describeListing(listing))
	return render(os.Stdout, joinKeys(listing.Keys, entries))
}

// describeListing says what was listed, which the rows do not: the store, and how much of it.
func describeListing(listing *storeListing) string {
	noun := "keys"
	if len(listing.Keys) == 1 {
		noun = "key"
	}
	line := fmt.Sprintf("%d %s in %s under %s", len(listing.Keys), noun, listing.Store, strings.Join(listing.Prefixes, ", "))
	if listing.Truncated {
		line += "; there are more, narrow with --prefix"
	}
	return line
}

// joinKeys puts beside each key the store holds the uses configuration makes of it. A key is
// matched by its name alone: the listing is of one store, and the entries are those of the
// Target whose cluster reads it.
func joinKeys(keys []string, entries []*secretEntry) []storeKey {
	uses := map[string][]secretUse{}
	for _, entry := range entries {
		if entry.Find != nil {
			continue
		}
		uses[entry.Key] = append(uses[entry.Key], entry.UsedBy...)
	}
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	rows := make([]storeKey, 0, len(sorted))
	for _, key := range sorted {
		used := uses[key]
		if used == nil {
			used = []secretUse{}
		}
		rows = append(rows, storeKey{Key: key, UsedBy: used})
	}
	return rows
}

// botChannel finds the bot for a Target: the Channel in the Target's Space that declares
// secrets.list. A Channel has no Target field, so this is the rule by convention.
func (c *inventoryClient) botChannel(target string) (string, error) {
	spaceSlug, _, found := strings.Cut(target, "/")
	if !found || spaceSlug == "" {
		return "", fmt.Errorf("--target %q: name the Target as space/target", target)
	}
	if _, err := c.targetID(target); err != nil {
		return "", err
	}
	spaceID, err := c.spaceID(spaceSlug)
	if err != nil {
		return "", err
	}
	channels, err := cubapi.ListChannels(c.ctx, c.client, cubapi.Where{}.SpaceID(goclientnew.UUID(spaceID)), cubapi.ListOpts{})
	if err != nil {
		return "", err
	}
	var bots []string
	for _, channel := range channels {
		if channel.Channel == nil {
			continue
		}
		if _, declared := channel.Channel.Commands[commandSecretsList]; declared {
			bots = append(bots, spaceSlug+"/"+channel.Channel.Slug)
		}
	}
	switch len(bots) {
	case 0:
		return "", fmt.Errorf("no Channel in Space %s declares %s: target %s has no secretsbot, or one older than v0.1.11; --channel names a bot elsewhere", spaceSlug, commandSecretsList, target)
	case 1:
		return bots[0], nil
	}
	sort.Strings(bots)
	return "", fmt.Errorf("several Channels in Space %s declare %s (%s); name one with --channel", spaceSlug, commandSecretsList, strings.Join(bots, ", "))
}

// storeListing runs secrets.list on the bot's Channel and waits for its answer.
func (c *inventoryClient) storeListing(channelRef, prefix string, timeout time.Duration) (*storeListing, error) {
	spaceSlug, channelSlug, found := strings.Cut(channelRef, "/")
	if !found || spaceSlug == "" || channelSlug == "" {
		return nil, fmt.Errorf("--channel %q: name the Channel as space/channel", channelRef)
	}
	spaceID, err := c.spaceID(spaceSlug)
	if err != nil {
		return nil, err
	}
	channels, err := cubapi.ListChannels(c.ctx, c.client,
		cubapi.Where{}.SpaceID(goclientnew.UUID(spaceID)).Slug(channelSlug), cubapi.ListOpts{})
	if err != nil {
		return nil, err
	}
	if len(channels) == 0 || channels[0].Channel == nil {
		return nil, fmt.Errorf("channel %s not found", channelRef)
	}
	if _, declared := channels[0].Channel.Commands[commandSecretsList]; !declared {
		return nil, fmt.Errorf("channel %s does not declare %s: its bot is not secretsbot, or is older than v0.1.11", channelRef, commandSecretsList)
	}
	params := map[string]any{}
	if prefix != "" {
		params["prefix"] = prefix
	}
	created, err := c.client.API.CreateCommandRunWithResponse(c.ctx, goclientnew.UUID(spaceID), &goclientnew.CreateCommandRunParams{},
		goclientnew.CommandRun{Command: commandSecretsList, ChannelID: channels[0].Channel.ChannelID, Params: params})
	if cubapi.IsAPIError(err, created) {
		return nil, cubapi.InterpretErrorGeneric(err, created)
	}
	if created.JSON200 == nil {
		return nil, fmt.Errorf("the server returned no run for %s", commandSecretsList)
	}
	run, err := c.awaitRun(goclientnew.UUID(spaceID), created.JSON200.CommandRunID, timeout)
	if err != nil {
		return nil, err
	}
	return listingOf(run, channelRef)
}

// listingOf reads the bot's answer from a finished run, or says why there is none.
func listingOf(run *goclientnew.CommandRun, channelRef string) (*storeListing, error) {
	switch run.Status {
	case "Completed":
	case "Rejected":
		return nil, fmt.Errorf("the bot on %s refused: %s", channelRef, run.ErrorMessage)
	default:
		reason := run.ErrorMessage
		if reason == "" {
			reason = "no answer from the bot; is it running?"
		}
		return nil, fmt.Errorf("%s on %s ended %s: %s", commandSecretsList, channelRef, run.Status, reason)
	}
	encoded, err := json.Marshal(run.Result)
	if err != nil {
		return nil, err
	}
	var listing storeListing
	if err := json.Unmarshal(encoded, &listing); err != nil {
		return nil, fmt.Errorf("the bot's answer is not a key listing: %w", err)
	}
	return &listing, nil
}

// awaitRun reads the run until it reaches a terminal status or the timeout elapses, letting
// the server hold each read open.
func (c *inventoryClient) awaitRun(spaceID, runID goclientnew.UUID, timeout time.Duration) (*goclientnew.CommandRun, error) {
	deadline := time.Now().Add(timeout)
	for {
		wait := max(1, min(25, int(time.Until(deadline).Seconds())))
		res, err := c.client.API.GetCommandRunWithResponse(c.ctx, spaceID, runID, &goclientnew.GetCommandRunParams{Wait: &wait})
		if cubapi.IsAPIError(err, res) {
			return nil, cubapi.InterpretErrorGeneric(err, res)
		}
		if res.JSON200 == nil || res.JSON200.CommandRun == nil {
			return nil, fmt.Errorf("the server returned no run for %s", uuid.UUID(runID))
		}
		run := res.JSON200.CommandRun
		switch run.Status {
		case "Completed", "Failed", "Rejected", "Canceled", "Expired", "TimedOut":
			return run, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("no answer from the bot after %s (run %s is %s)", timeout, uuid.UUID(runID), run.Status)
		}
	}
}

// keyRenderer returns how the -o value prints the keys. withUses says whether configuration
// was read, and so whether there is anything to say about what uses a key.
func keyRenderer(output string, noHeaders, withUses bool) (func(io.Writer, []storeKey) error, error) {
	switch {
	case output == "" || output == "wide":
		return func(out io.Writer, keys []storeKey) error {
			return writeKeyTable(out, keys, output == "wide", noHeaders, withUses)
		}, nil
	case output == "name":
		return func(out io.Writer, keys []storeKey) error {
			for _, key := range keys {
				fmt.Fprintln(out, key.Key)
			}
			return nil
		}, nil
	case output == "json":
		return func(out io.Writer, keys []storeKey) error {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			return encoder.Encode(keys)
		}, nil
	case strings.HasPrefix(output, "jq="):
		query, err := gojq.Parse(strings.TrimPrefix(output, "jq="))
		if err != nil {
			return nil, fmt.Errorf("-o jq: %w", err)
		}
		return func(out io.Writer, keys []storeKey) error { return writeJQ(out, query, keys) }, nil
	}
	return nil, fmt.Errorf("output format %q is not supported; use wide, name, json or jq=<expression>", output)
}

func writeKeyTable(out io.Writer, keys []storeKey, wide, noHeaders, withUses bool) error {
	table := tabwriter.NewWriter(out, 0, 0, 4, ' ', 0)
	headers := []string{"KEY"}
	if withUses {
		headers = append(headers, "USED BY")
		if wide {
			headers = append(headers, "UNITS")
		}
	}
	if !noHeaders {
		fmt.Fprintln(table, strings.Join(headers, "\t"))
	}
	for _, key := range keys {
		row := []string{key.Key}
		if withUses {
			entry := &secretEntry{UsedBy: key.UsedBy}
			row = append(row, orDash(entry.usedByResources()))
			if wide {
				row = append(row, orDash(entry.usedByUnits()))
			}
		}
		fmt.Fprintln(table, strings.Join(row, "\t"))
	}
	return table.Flush()
}

func orDash(names []string) string {
	if len(names) == 0 {
		return "-"
	}
	return strings.Join(names, ", ")
}
