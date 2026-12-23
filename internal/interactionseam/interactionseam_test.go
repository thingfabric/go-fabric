// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interactionseam_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/interactionseam"
)

// TestNodeOf: the node's part goes along with the context of its Subscribe,
// and neither another caller's nor one that entered a host has it.
func TestNodeOf(t *testing.T) {
	t.Parallel()
	read := false
	ctx := interactionseam.WithNode(t.Context(), interactionseam.SustainNode{
		BootstrapRead: func(context.Context) error { read = true; return nil },
	})
	node := interactionseam.NodeOf(ctx)
	if node.BootstrapRead == nil || node.BootstrapRead(ctx) != nil || !read {
		t.Fatalf("the context carries %+v, want the node's part", node)
	}
	for name, c := range map[string]context.Context{"another caller": t.Context(), "entered": hostcall.Enter(ctx)} {
		if n := interactionseam.NodeOf(c); n.BootstrapRead != nil || n.Wakefulness != nil || n.PeerFed != nil {
			t.Errorf("%s: %+v, want none", name, n)
		}
	}
}
