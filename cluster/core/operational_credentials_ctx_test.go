// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
)

type opcredsCtxKey struct{}

// ctxSeenStore records the opcredsCtxKey value of every ListFabrics.
type ctxSeenStore struct {
	*fakeStore
	mu   sync.Mutex
	seen []any
}

func (s *ctxSeenStore) ListFabrics(ctx context.Context) ([]mstore.FabricRecord, error) {
	s.mu.Lock()
	s.seen = append(s.seen, ctx.Value(opcredsCtxKey{}))
	s.mu.Unlock()
	return s.fakeStore.ListFabrics(ctx)
}

func (s *ctxSeenStore) take() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.seen
	s.seen = nil
	return out
}

// TestOpcredsStoreIOCarriesTheContext pins #814: the constructor's store
// I/O runs under OpcredsConfig.Context, and the unfiltered read under the
// read's own context, not under context.Background().
func TestOpcredsStoreIOCarriesTheContext(t *testing.T) {
	t.Parallel()
	st := &ctxSeenStore{fakeStore: newFakeStore()}
	ctor := context.WithValue(context.Background(), opcredsCtxKey{}, "ctor")
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5, Context: ctor})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	seen := st.take()
	if len(seen) == 0 {
		t.Fatal("the constructor listed no fabrics; the test no longer measures its I/O context")
	}
	for _, v := range seen {
		if v != "ctor" {
			t.Fatalf("constructor ListFabrics ctx value = %v, want ctor", v)
		}
	}

	read := contract.WithSubject(context.WithValue(context.Background(), opcredsCtxKey{}, "read"), contract.InternalSubject())
	if _, ok := oc.MatterRead(read, 0x0000); !ok { // NOCs, a local read: the unfiltered read
		t.Fatal("MatterRead(NOCs) failed")
	}
	seen = st.take()
	if len(seen) == 0 {
		t.Fatal("the read listed no fabrics")
	}
	for _, v := range seen {
		if v != "read" {
			t.Fatalf("read ListFabrics ctx value = %v, want read", v)
		}
	}
}
