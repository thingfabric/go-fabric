// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/client"
)

// TestUnavailableNodeTakesItsHooksFromHooksFor holds R3-fsm-3801: a node
// that failed to load is the registry's as any other, so a registry
// observer (the controller's update manager hand-off) sees its Deleted
// when the registry forgets it. Before the fix the unavailable node was
// built without the per-node hooks, and its Deleted never reached them.
func TestUnavailableNodeTakesItsHooksFromHooksFor(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		deleted []string
	)
	sr := newScriptedRegistry(t, func(st *client.MemoryStore) {
		seedCommissioned(1)(st)
		corruptCommissionedAt(t, st, "peer1")
	}, nil)
	sr.reg.OnNodeDeleted(func(_ context.Context, n *client.Node) {
		mu.Lock()
		deleted = append(deleted, n.ID())
		mu.Unlock()
	})
	broken := sr.reg.Get("peer1")
	if broken == nil || !errors.Is(broken.LoadError(), client.ErrLoadFailed) {
		t.Fatalf("peer1 %v, want a node that failed to load", broken)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sr.reg.Forget(ctx, broken); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "peer1" {
		t.Fatalf("HooksFor's Deleted ran for %v, want once for peer1", deleted)
	}
}
