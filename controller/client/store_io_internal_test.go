// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/store"
)

// storeIOKey is a value NewRegistry's context carries.
type storeIOKey struct{}

// ctxStore records the storeIOKey value and the error of each entry
// write's context.
type ctxStore struct {
	Store
	mu   sync.Mutex
	seen []string
}

func (s *ctxStore) note(ctx context.Context) {
	v, _ := ctx.Value(storeIOKey{}).(string)
	if ctx.Err() != nil {
		v += " (ended)"
	}
	s.mu.Lock()
	s.seen = append(s.seen, v)
	s.mu.Unlock()
}

func (s *ctxStore) SaveEntries(ctx context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error {
	s.note(ctx)
	return s.Store.SaveEntries(ctx, nodeID, entries)
}

func (s *ctxStore) EraseEntries(ctx context.Context, nodeID string, keys ...store.SettingKey) error {
	s.note(ctx)
	return s.Store.EraseEntries(ctx, nodeID, keys...)
}

func (s *ctxStore) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.seen
	s.seen = nil
	return seen
}

// TestNodeStoreIOUnderRegistryLifetime: a write a node makes on its own,
// with no caller's context, carries NewRegistry's values, and the
// registry's ended lifetime does not end it (issue 814).
func TestNodeStoreIOUnderRegistryLifetime(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	st := &ctxStore{Store: h.store}
	cfg := h.config()
	cfg.Store = st
	r, err := NewRegistry(context.WithValue(context.Background(), storeIOKey{}, "daemon"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	n, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: h.fabric.FabricIndex, NodeID: 0x42}, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := st.take()
	if len(seen) == 0 {
		t.Fatal("ForAddress wrote no entry")
	}
	for _, v := range seen {
		if v != "daemon" {
			t.Fatalf("ForAddress wrote under %q, want NewRegistry's %q", v, "daemon")
		}
	}
	r.cancel() // the lifetime ends, as Close ends it
	if err := n.ClearOnboardingCode(); err != nil {
		t.Fatal(err)
	}
	if seen := st.take(); len(seen) != 1 || seen[0] != "daemon" {
		t.Fatalf("the write after the lifetime ended ran under %q, want %q", seen, "daemon")
	}
}
