// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package memstore_test

// The tests that held endpointtest.FakeStore, the wrapper this store
// replaced (wave v0.36.0, C7), to the numbering every implementation of
// endpoint.Store must follow (review II, R2-P6-test-0612).

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/memstore"
)

// TestEraseEndpointsDropsEveryRow: EraseEndpoints drops every row and the
// next assignment is 2 again, as the factory reset expects of a store.
func TestEraseEndpointsDropsEveryRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := memstore.New()
	for _, k := range []string{"a", "b"} {
		if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey(k), Scope: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EraseEndpoints(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, _ := s.ListEndpoints(ctx, ""); len(recs) != 0 {
		t.Fatalf("records after the erase: %v", recs)
	}
	if id, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey("c"), Scope: "s"}); err != nil || id != 2 {
		t.Fatalf("first number after the erase %d (%v), want 2", id, err)
	}
}

// TestNumbersAsThePortRequires: the store keeps the number stored
// for a source when a record re-states it with 0 — before, it handed out a
// fresh one, which no real store does — lists ascending by number, and
// wraps past the top skipping the numbers still held (review II,
// R2-P6-test-0612).
func TestNumbersAsThePortRequires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := memstore.New()
	upsert := func(key string, id uint16) datatype.EndpointNumber {
		t.Helper()
		got, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey(key), Scope: "s", EndpointID: datatype.EndpointNumber(id)})
		if err != nil {
			t.Fatalf("UpsertEndpointAssigning(%s, %d): %v", key, id, err)
		}
		return got
	}
	first := upsert("a", 0)
	if again := upsert("a", 0); again != first {
		t.Errorf("a known source re-stated with 0 got %d, want its stored %d", again, first)
	}
	if top := upsert("top", 65534); top != 65534 {
		t.Fatalf("explicit top number: %d", top)
	}
	if wrapped := upsert("b", 0); wrapped != first+1 {
		t.Errorf("the allocation past the top got %d, want %d (wrapped to 2, %d held)", wrapped, first+1, first)
	}
	recs, err := s.ListEndpoints(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint16, 0, len(recs))
	for _, r := range recs {
		ids = append(ids, uint16(r.EndpointID))
	}
	if !slices.IsSorted(ids) || len(ids) != 3 {
		t.Errorf("ListEndpoints numbers %v, want three, ascending", ids)
	}
}
