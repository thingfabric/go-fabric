// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestReusedRecordTakesTheNewScope: a source that moves from scope A to
// scope B keeps its endpoint number, and its record moves to B, so an
// owner that lists (or erases) B's numbers finds it; absent from both
// scopes, it keeps its record (nothing is collected).
func TestReusedRecordTakesTheNewScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := newFakeStore()
	a, err := endpoint.New(store, endpoint.Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	key := endpoint.StringKey("lamp")
	lamp := endpoint.Spec{StableKey: key, DeviceType: 0x010A, FriendlyName: "Lamp", Source: specSource{deviceType: 0x010A}}
	assemble := func(snaps ...endpoint.Snapshot) {
		t.Helper()
		if _, err := a.Assemble(ctx, snaps); err != nil {
			t.Fatal(err)
		}
	}

	assemble(endpoint.Snapshot{Scope: "A", Endpoints: []endpoint.Spec{lamp}})
	id := store.rows[key].EndpointID
	assemble(endpoint.Snapshot{Scope: "A"}, endpoint.Snapshot{Scope: "B", Endpoints: []endpoint.Spec{lamp}})
	rec, ok := store.rows[key]
	if !ok || rec.EndpointID != id || rec.Scope != "B" {
		t.Fatalf("after the move: %+v (stored %v), want endpoint %d under scope B", rec, ok, id)
	}
	assemble(endpoint.Snapshot{Scope: "A"}, endpoint.Snapshot{Scope: "B"})
	if rec, ok := store.rows[key]; !ok || rec.EndpointID != id {
		t.Errorf("absent from every snapshot, the record is %+v (stored %v), want it kept at %d", rec, ok, id)
	}
}
