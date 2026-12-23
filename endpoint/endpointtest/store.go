// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//nolint:thelper // each case is a test body that RunStore runs as a subtest, not a helper: its failures belong to its own lines
package endpointtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// OpenStore returns a fresh, empty [endpoint.Store] for one case of
// [RunStore]. It may register cleanups on t.
type OpenStore func(t *testing.T) endpoint.Store

// RunStore is the contract test of the identity port [endpoint.Store]: it
// runs every case against stores from open, each case on a store of its
// own. endpoint/memstore and endpoint/sqlitestore run it against
// themselves, and a host with a store of its own runs it against that one
// — a store that passes numbers endpoints as the shipped two do.
//
//	func TestMyStore(t *testing.T) {
//		endpointtest.RunStore(t, func(t *testing.T) endpoint.Store { return mystore.Open(t.TempDir()) })
//	}
//
// The cases check what the port's documentation promises
// (endpoint/identity.go, [endpoint.AllocateNumber]): the round trip and
// [endpoint.ErrNotFound], a known source keeping its number, the counter
// that never rewinds on a removal, a number placed by hand lifting it, the
// wrap past [endpoint.LastBridgedEndpoint] skipping the numbers held,
// [endpoint.ErrEndpointsExhausted] on a full range, the factory reset's
// erase, the order and scope of ListEndpoints, and distinct numbers under
// concurrent use. They do not check a store's encoding or its persistence
// across a reopen.
//
// skip names the cases the caller covers with a test of its own — the
// "exhausted" case holds every number through the port, 65533 upserts, and
// a store whose own test can fill the range in bulk passes it there. A
// name that is no case fails t, so the list cannot outlive the case.
func RunStore(t *testing.T, open OpenStore, skip ...string) {
	t.Helper()
	for _, name := range skip {
		if !slices.ContainsFunc(storeCases, func(c storeCase) bool { return c.name == name }) {
			t.Fatalf("RunStore: no case %q to skip", name)
		}
	}
	for _, c := range storeCases {
		t.Run(c.name, func(t *testing.T) {
			if slices.Contains(skip, c.name) {
				t.Skip("covered by the store's own test")
			}
			c.run(context.Background(), t, open(t))
		})
	}
}

type storeCase struct {
	name string
	run  func(ctx context.Context, t *testing.T, s endpoint.Store)
}

var storeCases = []storeCase{
	{"round-trip", storeRoundTrip},
	{"known-source-keeps-its-number", storeKnownSourceKeepsItsNumber},
	{"removed-number-not-reissued", storeRemovedNumberNotReissued},
	{"explicit-number", storeExplicitNumber},
	{"list-ordered-and-scoped", storeListOrderedAndScoped},
	{"wrap-skips-held", storeWrapSkipsHeld},
	{"exhausted", storeExhausted},
	{"erase-restarts-numbering", storeEraseRestartsNumbering},
	{"concurrent-allocation", storeConcurrentAllocation},
}

// upsert is UpsertEndpointAssigning of key in scope "s" with id (0
// allocates), failing t on an error.
func upsert(ctx context.Context, t *testing.T, s endpoint.Store, key string, id datatype.EndpointNumber) datatype.EndpointNumber {
	t.Helper()
	got, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey(key), Scope: "s", EndpointID: id, DeviceType: 0x0100})
	if err != nil {
		t.Fatalf("UpsertEndpointAssigning(%s, %d): %v", key, id, err)
	}
	return got
}

func remove(ctx context.Context, t *testing.T, s endpoint.Store, key string) {
	t.Helper()
	if err := s.RemoveEndpoint(ctx, endpoint.StringKey(key)); err != nil {
		t.Fatalf("RemoveEndpoint(%s): %v", key, err)
	}
}

// storeRoundTrip: a miss is ErrNotFound, the first number is 2, a record
// reads back as written, and a removal — twice — leaves a miss.
func storeRoundTrip(ctx context.Context, t *testing.T, s endpoint.Store) {
	if _, err := s.GetEndpoint(ctx, endpoint.StringKey("a")); !errors.Is(err, endpoint.ErrNotFound) {
		t.Fatalf("GetEndpoint on a miss = %v, want ErrNotFound", err)
	}
	if id := upsert(ctx, t, s, "a", 0); id != endpoint.FirstBridgedEndpoint {
		t.Fatalf("first number = %d, want %d", id, endpoint.FirstBridgedEndpoint)
	}
	rec, err := s.GetEndpoint(ctx, endpoint.StringKey("a"))
	if err != nil || rec.Key.String() != "a" || rec.Scope != "s" || rec.EndpointID != 2 || rec.DeviceType != 0x0100 {
		t.Fatalf("GetEndpoint = %+v, %v", rec, err)
	}
	remove(ctx, t, s, "a")
	remove(ctx, t, s, "a") // idempotent
	if _, err := s.GetEndpoint(ctx, endpoint.StringKey("a")); !errors.Is(err, endpoint.ErrNotFound) {
		t.Fatalf("GetEndpoint after the remove = %v, want ErrNotFound", err)
	}
}

// storeKnownSourceKeepsItsNumber: a known source re-stated — with 0 or with
// another number — keeps the number stored for it and takes the record's
// scope and device type.
func storeKnownSourceKeepsItsNumber(ctx context.Context, t *testing.T, s endpoint.Store) {
	first := upsert(ctx, t, s, "a", 0)
	if again := upsert(ctx, t, s, "a", 0); again != first {
		t.Fatalf("a known source re-stated with 0 got %d, want its stored %d", again, first)
	}
	id, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey("a"), Scope: "t", EndpointID: 40, DeviceType: 0x010E})
	if err != nil || id != first {
		t.Fatalf("re-stated with 40 = %d, %v; want its stored %d", id, err, first)
	}
	rec, err := s.GetEndpoint(ctx, endpoint.StringKey("a"))
	if err != nil || rec.Scope != "t" || rec.EndpointID != first || rec.DeviceType != 0x010E {
		t.Fatalf("GetEndpoint = %+v, %v; want scope t, number %d, device type 0x010E", rec, err, first)
	}
}

// storeRemovedNumberNotReissued: the counter never rewinds on a removal.
func storeRemovedNumberNotReissued(ctx context.Context, t *testing.T, s endpoint.Store) {
	upsert(ctx, t, s, "a", 0)
	b := upsert(ctx, t, s, "b", 0)
	remove(ctx, t, s, "b")
	if id := upsert(ctx, t, s, "c", 0); id == b || id != 4 {
		t.Fatalf("number after removing %d = %d, want 4", b, id)
	}
}

// storeExplicitNumber: a number placed by hand is taken and lifts the
// counter past it; a number held, or one past LastBridgedEndpoint, is
// refused.
func storeExplicitNumber(ctx context.Context, t *testing.T, s endpoint.Store) {
	if id := upsert(ctx, t, s, "a", 100); id != 100 {
		t.Fatalf("explicit number = %d, want 100", id)
	}
	if id := upsert(ctx, t, s, "b", 0); id != 101 {
		t.Fatalf("number after an explicit 100 = %d, want 101", id)
	}
	for _, id := range []datatype.EndpointNumber{100, endpoint.LastBridgedEndpoint + 1} {
		if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey(fmt.Sprint("x", id)), Scope: "s", EndpointID: id}); err == nil {
			t.Errorf("explicit number %d succeeded", id)
		}
	}
}

// storeListOrderedAndScoped: ListEndpoints is ascending by number; an
// empty scope lists every scope.
func storeListOrderedAndScoped(ctx context.Context, t *testing.T, s endpoint.Store) {
	upsert(ctx, t, s, "c", 9)
	upsert(ctx, t, s, "a", 3)
	if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey("b"), Scope: "other", EndpointID: 5}); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListEndpoints(ctx, "")
	if err != nil || len(all) != 3 || all[0].EndpointID != 3 || all[1].EndpointID != 5 || all[2].EndpointID != 9 {
		t.Fatalf(`ListEndpoints("") = %+v, %v; want 3, 5, 9`, all, err)
	}
	scoped, err := s.ListEndpoints(ctx, "s")
	if err != nil || len(scoped) != 2 || scoped[0].Key.String() != "a" || scoped[1].Key.String() != "c" {
		t.Fatalf("ListEndpoints(s) = %+v, %v; want a, c", scoped, err)
	}
}

// storeWrapSkipsHeld: past LastBridgedEndpoint the allocation wraps to the
// first free number from FirstBridgedEndpoint, skipping the numbers held.
func storeWrapSkipsHeld(ctx context.Context, t *testing.T, s endpoint.Store) {
	for _, k := range []string{"a", "b", "c"} {
		upsert(ctx, t, s, k, 0) // 2, 3, 4
	}
	remove(ctx, t, s, "b")
	upsert(ctx, t, s, "high", endpoint.LastBridgedEndpoint-1)
	if got := upsert(ctx, t, s, "top", 0); got != endpoint.LastBridgedEndpoint {
		t.Fatalf("allocated %d, want the last number %d", got, endpoint.LastBridgedEndpoint)
	}
	if got := upsert(ctx, t, s, "wrapped", 0); got != 3 {
		t.Fatalf("allocated %d past the top, want the first free number 3 (2 and 4 held)", got)
	}
	if got := upsert(ctx, t, s, "next", 0); got != 5 {
		t.Fatalf("allocated %d, want 5", got)
	}
}

// storeExhausted: ErrEndpointsExhausted only once every number from
// FirstBridgedEndpoint to LastBridgedEndpoint is held; freeing one makes it
// the next.
func storeExhausted(ctx context.Context, t *testing.T, s endpoint.Store) {
	for n := endpoint.FirstBridgedEndpoint; n <= endpoint.LastBridgedEndpoint; n++ {
		if id := upsert(ctx, t, s, strconv.Itoa(int(n)), 0); id != n {
			t.Fatalf("filling the range allocated %d, want %d", id, n)
		}
	}
	if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey("full"), Scope: "s"}); !errors.Is(err, endpoint.ErrEndpointsExhausted) {
		t.Fatalf("allocation on a full range = %v, want ErrEndpointsExhausted", err)
	}
	remove(ctx, t, s, "70")
	remove(ctx, t, s, "7")
	if id := upsert(ctx, t, s, "wrapped", 0); id != 7 {
		t.Fatalf("number after the wrap = %d, want the first free 7", id)
	}
	if id := upsert(ctx, t, s, "next", 0); id != 70 {
		t.Fatalf("next number = %d, want 70", id)
	}
}

// storeEraseRestartsNumbering: the factory reset's erase drops every record
// in every scope and the next number is FirstBridgedEndpoint again; a
// removal afterwards still does not reissue.
func storeEraseRestartsNumbering(ctx context.Context, t *testing.T, s endpoint.Store) {
	for i := range 4 {
		upsert(ctx, t, s, strconv.Itoa(i), 0)
	}
	if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: endpoint.StringKey("other"), Scope: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.EraseEndpoints(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, err := s.ListEndpoints(ctx, ""); err != nil || len(recs) != 0 {
		t.Fatalf("records after the erase %+v (%v), want none", recs, err)
	}
	if id := upsert(ctx, t, s, "0", 0); id != endpoint.FirstBridgedEndpoint {
		t.Fatalf("first number after the erase %d, want %d", id, endpoint.FirstBridgedEndpoint)
	}
	b := upsert(ctx, t, s, "1", 0)
	remove(ctx, t, s, "1")
	if id := upsert(ctx, t, s, "2", 0); id == b {
		t.Fatalf("after the erase a removal reissued %d", b)
	}
}

// storeConcurrentAllocation: allocations from several goroutines, beside
// lists, are distinct numbers.
func storeConcurrentAllocation(ctx context.Context, t *testing.T, s endpoint.Store) {
	const goroutines, each = 8, 25
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range each {
				key := endpoint.StringKey(fmt.Sprintf("%d-%d", g, i))
				if _, err := s.UpsertEndpointAssigning(ctx, endpoint.Record{Key: key, Scope: "s"}); err != nil {
					t.Error(err)
					return
				}
				if _, err := s.ListEndpoints(ctx, "s"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	all, err := s.ListEndpoints(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]datatype.EndpointNumber, 0, len(all))
	for _, r := range all {
		ids = append(ids, r.EndpointID)
	}
	slices.Sort(ids)
	d := slices.Compact(ids)
	if len(d) != goroutines*each || len(all) != goroutines*each {
		t.Fatalf("%d records, %d distinct numbers; want %d of each", len(all), len(d), goroutines*each)
	}
}
