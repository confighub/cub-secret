// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func TestJoinKeysPutsUsesBesideTheKeysTheStoreHolds(t *testing.T) {
	entries := []*secretEntry{
		{Key: "/app/token", UsedBy: []secretUse{{Space: "app-prod", Unit: "secrets", Resource: "app/app-secrets"}}},
		{Key: "/app/token", UsedBy: []secretUse{{Space: "worker-prod", Unit: "secrets", Resource: "worker/worker-secrets"}}},
		{Key: "/app/missing", UsedBy: []secretUse{{Space: "app-prod", Unit: "secrets", Resource: "app/app-secrets"}}},
		{Key: "/app", Find: &secretFind{}, UsedBy: []secretUse{{Resource: "app/everything"}}},
	}
	rows := joinKeys([]string{"/unused/key", "/app/token"}, entries)
	if len(rows) != 2 || rows[0].Key != "/app/token" || rows[1].Key != "/unused/key" {
		t.Fatalf("rows = %+v; want the two keys the store holds, sorted", rows)
	}
	if len(rows[0].UsedBy) != 2 {
		t.Errorf("uses of /app/token = %+v; want both", rows[0].UsedBy)
	}
	if rows[1].UsedBy == nil || len(rows[1].UsedBy) != 0 {
		t.Errorf("uses of /unused/key = %#v; want an empty list, which json prints as []", rows[1].UsedBy)
	}
}

func TestKeyTable(t *testing.T) {
	rows := joinKeys([]string{"/app/token", "/unused/key"}, []*secretEntry{
		{Key: "/app/token", UsedBy: []secretUse{{Space: "app-prod", Unit: "secrets", Resource: "app/app-secrets"}}},
	})
	var out bytes.Buffer
	if err := writeKeyTable(&out, rows, true, false, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "KEY") || !strings.Contains(lines[0], "USED BY") || !strings.Contains(lines[0], "UNITS") {
		t.Fatalf("table =\n%s", out.String())
	}
	if !strings.Contains(lines[1], "app/app-secrets") || !strings.Contains(lines[1], "app-prod/secrets") {
		t.Errorf("row = %q; want the resource and the unit", lines[1])
	}
	if fields := strings.Fields(lines[2]); len(fields) != 3 || fields[1] != "-" || fields[2] != "-" {
		t.Errorf("row = %q; want dashes for a key nothing names", lines[2])
	}

	// With no configuration read there is nothing to say about uses.
	out.Reset()
	if err := writeKeyTable(&out, rows, false, false, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "USED BY") || strings.Contains(out.String(), "-\n") {
		t.Errorf("table with no configuration =\n%s", out.String())
	}
}

func TestListingOf(t *testing.T) {
	listing, err := listingOf(&goclientnew.CommandRun{Status: "Completed", Result: map[string]any{
		"store": "aws ParameterStore us-test-1", "prefixes": []any{"/"}, "keys": []any{"/a", "/b"}, "count": 2, "truncated": true,
	}}, "prod/secretsbot")
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Keys) != 2 || !listing.Truncated {
		t.Errorf("listing = %+v", listing)
	}
	if line := describeListing(listing); !strings.Contains(line, "2 keys in aws ParameterStore us-test-1 under /") || !strings.Contains(line, "--prefix") {
		t.Errorf("description = %q", line)
	}

	_, err = listingOf(&goclientnew.CommandRun{Status: "Rejected", ErrorMessage: "this bot does not list keys"}, "prod/secretsbot")
	if err == nil || !strings.Contains(err.Error(), "refused: this bot does not list keys") {
		t.Errorf("err = %v; want the bot's refusal", err)
	}
	_, err = listingOf(&goclientnew.CommandRun{Status: "Expired"}, "prod/secretsbot")
	if err == nil || !strings.Contains(err.Error(), "is it running") {
		t.Errorf("err = %v; want a hint that the bot may be down", err)
	}
}
