// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/node"
)

// TestGroupSendSocketFailureAtStart (owner decision 2026-12-07): a group
// send socket that does not open is ErrStartIncomplete only when the
// served topology assembles a Groups server — a bridged OnOff plug-in
// unit carries one; a node without one only logs it and starts cleanly.
func TestGroupSendSocketFailureAtStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		withGroups bool
	}{
		{"no Groups server", false},
		{"Groups server assembled", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			n := newNode(t, minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db"))))
			if c.withGroups {
				if err := n.Aggregator().Add(ctx, newPlug(t, "plug")); err != nil {
					t.Fatal(err)
				}
			}
			// Not an address: the socket cannot open.
			node.SetGroupSendAddr(n, "not-an-address")
			err := n.Start(ctx)
			if !c.withGroups {
				if err != nil {
					t.Fatalf("Start without a Groups server = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, node.ErrStartIncomplete) || !strings.Contains(err.Error(), "group send socket") {
				t.Fatalf("Start with a Groups server = %v, want ErrStartIncomplete naming the group send socket", err)
			}
			if n.LocalAddr() == "" {
				t.Fatal("the incomplete Start left the node not serving")
			}
		})
	}
}
