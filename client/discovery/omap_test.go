// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"slices"
	"testing"
)

// TestOmap_Order: the map iterates in insertion order; setting an existing
// key keeps its place, deleting and setting again moves it to the end.
func TestOmap_Order(t *testing.T) {
	t.Parallel()
	o := newOmap[string, int]()
	for i, k := range []string{"a", "b", "c", "d"} {
		o.set(k, i)
	}
	o.set("b", 10)
	if !o.del("c") || o.del("c") {
		t.Fatal("del reports the wrong presence")
	}
	o.del("a")
	o.set("a", 20)
	if got, want := o.snapshotKeys(), []string{"b", "d", "a"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	if got, want := o.values(), []int{10, 3, 20}; !slices.Equal(got, want) {
		t.Fatalf("values %v, want %v", got, want)
	}
	if k, ok := o.first(); !ok || k != "b" || o.len() != 3 {
		t.Fatalf("first %q %v, len %d", k, ok, o.len())
	}
	o.clear()
	if _, ok := o.first(); ok || o.len() != 0 || len(o.values()) != 0 {
		t.Fatal("clear left entries")
	}
}
