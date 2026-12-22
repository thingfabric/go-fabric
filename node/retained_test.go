// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// retainedKeys renders a Retained listing as key → number.
func retainedKeys(t *testing.T, got []node.RetainedEndpoint) map[string]uint16 {
	t.Helper()
	out := map[string]uint16{}
	for _, r := range got {
		out[r.Key.String()] = uint16(r.EndpointID)
	}
	return out
}

// storedNumber is the endpoint number the store holds for key.
func storedNumber(t *testing.T, eps *epmem.Store, key string) datatype.EndpointNumber {
	t.Helper()
	rec, err := eps.GetEndpoint(t.Context(), endpoint.StringKey(key))
	if err != nil {
		t.Fatalf("GetEndpoint(%s): %v", key, err)
	}
	return rec.EndpointID
}

// TestRetainedListsStoredKeysNoEndpointServes (#668): Retained lists the
// keys of a partition that hold a stored endpoint number and no served
// endpoint — a removed key in the running process, and after a restart on
// the same store every key not added again, parts included — with their
// numbers, sorted; a served key is not listed, nor another partition's;
// Aggregator.Retained is the default partition's; a re-add deletes the
// reservation's settings row; forgetting every listed key empties it.
func TestRetainedListsStoredKeysNoEndpointServes(t *testing.T) {
	ctx := t.Context()
	eps := epmem.New()
	creds := memstore.New()
	cfgOf := func() node.Config {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: creds, Endpoints: eps}
		return cfg
	}

	// Run 1: keep, gone (with parts gp1 and gp2) and rm are served; rm is
	// removed.
	n1 := newNode(t, cfgOf())
	agg1 := n1.Aggregator()
	for _, ep := range []node.Endpoint{kitLight(t, "keep"), bridgedWithParts(t, "gone", "gp1", "gp2"), kitLight(t, "rm")} {
		if err := agg1.Add(ctx, ep); err != nil {
			t.Fatal(err)
		}
	}
	if err := n1.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := agg1.Retained(ctx); err != nil || len(got) != 0 {
		t.Fatalf("Retained with every key served: %v, %v; want none", got, err)
	}
	rmID, ok := servedNumberOf(n1, "rm")
	if !ok {
		t.Fatal("rm not served")
	}
	if err := agg1.Remove(ctx, endpoint.StringKey("rm")); err != nil {
		t.Fatal(err)
	}
	got, err := agg1.Retained(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]uint16{"rm": uint16(rmID)}; !reflect.DeepEqual(retainedKeys(t, got), want) {
		t.Fatalf("Retained after Remove(rm) = %v, want %v", retainedKeys(t, got), want)
	}
	if err := n1.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// Run 2 on the same stores: only keep returns; partition other holds
	// a removed key of its own.
	n2 := newNode(t, cfgOf())
	agg2 := n2.Aggregator()
	if err := agg2.Add(ctx, kitLight(t, "keep")); err != nil {
		t.Fatal(err)
	}
	other := agg2.Partition("other")
	if err := other.Add(ctx, kitLight(t, "o1")); err != nil {
		t.Fatal(err)
	}
	if err := n2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := other.Remove(ctx, endpoint.StringKey("o1")); err != nil {
		t.Fatal(err)
	}
	want := map[string]uint16{
		"gone": uint16(storedNumber(t, eps, "gone")),
		"gp1":  uint16(storedNumber(t, eps, "gp1")),
		"gp2":  uint16(storedNumber(t, eps, "gp2")),
		"rm":   uint16(rmID),
	}
	got, err = agg2.Retained(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(retainedKeys(t, got), want) {
		t.Fatalf("Retained after the restart = %v, want %v", retainedKeys(t, got), want)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Key.String() >= got[i].Key.String() {
			t.Fatalf("Retained not sorted by key: %v", retainedKeys(t, got))
		}
	}
	def, err := agg2.Partition(node.Scope).Retained(ctx)
	if err != nil || !reflect.DeepEqual(def, got) {
		t.Fatalf("Partition(Scope).Retained = %v, %v; want Aggregator.Retained's %v", def, err, got)
	}
	o, err := other.Retained(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if w := map[string]uint16{"o1": uint16(storedNumber(t, eps, "o1"))}; !reflect.DeepEqual(retainedKeys(t, o), w) {
		t.Fatalf("other's Retained = %v, want %v", retainedKeys(t, o), w)
	}

	// A re-add of rm releases its reservation: the row is deleted, not
	// blanked, and rm is served again with its number.
	const rmRow = "endpoint_number_reserved.rm"
	if v, ok, err := creds.GetSetting(ctx, store.Setting(rmRow)); err != nil || !ok || v == "" {
		t.Fatalf("rm's reservation row before the re-add: %q, %v, %v; want a tree", v, ok, err)
	}
	if err := agg2.Add(ctx, kitLight(t, "rm")); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := creds.GetSetting(ctx, store.Setting(rmRow)); err != nil || ok {
		t.Fatalf("rm's reservation row after the re-add: %q, %v, %v; want it deleted", v, ok, err)
	}
	if id, _ := servedNumberOf(n2, "rm"); id != rmID {
		t.Fatalf("rm re-added at %d, want its stored %d", id, rmID)
	}
	got, err = agg2.Retained(ctx)
	if err != nil {
		t.Fatal(err)
	}
	delete(want, "rm")
	if !reflect.DeepEqual(retainedKeys(t, got), want) {
		t.Fatalf("Retained after the re-add of rm = %v, want %v", retainedKeys(t, got), want)
	}

	// Forgetting every retained key empties the listing; the served keys
	// keep their records.
	for _, r := range got {
		if err := agg2.Forget(ctx, r.Key); err != nil {
			t.Fatalf("Forget(%s): %v", r.Key, err)
		}
	}
	if got, err := agg2.Retained(ctx); err != nil || len(got) != 0 {
		t.Fatalf("Retained after forgetting every key = %v, %v; want none", retainedKeys(t, got), err)
	}
	for _, k := range []string{"keep", "rm", "o1"} {
		if !hasEndpointRecord(t, eps, k) {
			t.Errorf("the record of %s did not survive forgetting the default partition's retained keys", k)
		}
	}
}

// TestRetainedForgetAfterAddsKeepsParentNumber (#668, review M1): a host
// that applies its declaration's Adds first and then forgets what Retained
// lists keeps the number of a parent it re-added with fewer parts. The
// Add of X releases the reservation of X's whole tree — no
// endpoint_number_reserved row remains for any of its keys — so the
// Forget of the dropped part X/p2 erases p2 alone. A part key served by
// another partition's endpoint is not listed.
func TestRetainedForgetAfterAddsKeepsParentNumber(t *testing.T) {
	ctx := t.Context()
	eps := epmem.New()
	creds := memstore.New()
	cfgOf := func() node.Config {
		cfg := minimalConfig(nil)
		cfg.Store = node.StorePorts{Credentials: creds, Endpoints: eps}
		return cfg
	}

	// Run 1: X with parts p1, p2 and p3 is served, then removed.
	n1 := newNode(t, cfgOf())
	agg1 := n1.Aggregator()
	if err := agg1.Add(ctx, bridgedWithParts(t, "X", "p1", "p2", "p3")); err != nil {
		t.Fatal(err)
	}
	if err := n1.Start(ctx); err != nil {
		t.Fatal(err)
	}
	xID, ok := servedNumberOf(n1, "X")
	if !ok {
		t.Fatal("X not served")
	}
	if err := agg1.Remove(ctx, endpoint.StringKey("X")); err != nil {
		t.Fatal(err)
	}
	if err := n1.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	// Run 2: the declaration names X with p1 alone, and partition other
	// serves z with part p3. The Adds come first.
	n2 := newNode(t, cfgOf())
	agg2 := n2.Aggregator()
	if err := agg2.Add(ctx, bridgedWithParts(t, "X", "p1")); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"X", "p1", "p2", "p3"} {
		if v, ok, err := creds.GetSetting(ctx, store.Setting("endpoint_number_reserved."+k)); err != nil || ok {
			t.Fatalf("reservation row of %s after the Add of X: %q, %v, %v; want it deleted", k, v, ok, err)
		}
	}
	if err := agg2.Partition("other").Add(ctx, bridgedWithParts(t, "z", "p3")); err != nil {
		t.Fatal(err)
	}
	if err := n2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := agg2.Retained(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]uint16{"p2": uint16(storedNumber(t, eps, "p2"))}; !reflect.DeepEqual(retainedKeys(t, got), want) {
		t.Fatalf("Retained after the Adds = %v, want %v", retainedKeys(t, got), want)
	}
	if err := agg2.Forget(ctx, endpoint.StringKey("p2")); err != nil {
		t.Fatal(err)
	}
	if id, ok := servedNumberOf(n2, "X"); !ok || id != xID {
		t.Fatalf("X served at %d (%v) after Forget(p2), want its stored %d", id, ok, xID)
	}
	if got := storedNumber(t, eps, "X"); got != xID {
		t.Fatalf("X's stored number after Forget(p2) = %d, want %d", got, xID)
	}
	if hasEndpointRecord(t, eps, "p2") {
		t.Fatal("p2's record survived its Forget")
	}
	for _, k := range []string{"p1", "p3"} {
		if !hasEndpointRecord(t, eps, k) {
			t.Errorf("the record of served part %s did not survive Forget(p2)", k)
		}
	}
}
