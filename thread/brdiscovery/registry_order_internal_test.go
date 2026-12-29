// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package brdiscovery

import (
	"slices"
	"testing"
	"time"
)

// listed is the ExtAddress of every entry in List's order.
func listed(r *Registry) []string {
	entries := r.List()
	out := make([]string, 0, len(entries))
	for i := range entries {
		out = append(out, entries[i].ExtAddress)
	}
	return out
}

// TestRegistryListOrder: List names the entries in the order they were
// first seen; an update keeps an entry's place, a pruned entry that comes
// back is the last one, and the entries pruned by one call are told in
// that order.
func TestRegistryListOrder(t *testing.T) {
	t.Parallel()
	r, stub, clk := newTestRegistry(t)
	name := func(i int) string { return makeXA(i) + "._meshcop._udp.local" }
	for _, i := range []int{7, 3, 9, 1, 5} {
		stub.discover(t, name(i), txt{"xa": makeXA(i)}, "")
	}
	stub.discover(t, name(3), txt{"xa": makeXA(3), "nn": "Home"}, "")
	if got, want := listed(r), []string{makeXA(7), makeXA(3), makeXA(9), makeXA(1), makeXA(5)}; !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	var removed []string
	r.OnChange(func(e Event) {
		if e.Kind == EventRemoved {
			removed = append(removed, e.Entry.ExtAddress)
		}
	})
	for _, i := range []int{1, 9, 7} {
		stub.gone(name(i))
	}
	clk.StepWall(StaleRetention + time.Second)
	if got, want := listed(r), []string{makeXA(3), makeXA(5)}; !slices.Equal(got, want) {
		t.Fatalf("after the prune %v, want %v", got, want)
	}
	if want := []string{makeXA(7), makeXA(9), makeXA(1)}; !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	stub.discover(t, name(7), txt{"xa": makeXA(7)}, "")
	if got, want := listed(r), []string{makeXA(3), makeXA(5), makeXA(7)}; !slices.Equal(got, want) {
		t.Fatalf("after the return %v, want %v", got, want)
	}
}

// TestRegistryInstancesOfOneRouterAreCapped: instances that all name one
// border router reach the cap with nothing without an xa to drop; the
// router goes with its instances, and the next one is taken.
func TestRegistryInstancesOfOneRouterAreCapped(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	for i := range maxInstances {
		stub.discover(t, makeXA(i)+"._meshcop._udp.local", txt{"xa": makeXA(1)}, "")
	}
	stub.discover(t, "next._meshcop._udp.local", txt{"xa": makeXA(2)}, "")
	if got, want := listed(r), []string{makeXA(2)}; !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
}
