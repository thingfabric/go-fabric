// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"runtime"
	"runtime/debug"
	"slices"
	"testing"
	"time"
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

// TestOmap_N3Disc2 (N3-disc-2): deleting every key costs about as much a
// key whatever the map's size. The time of the larger map is compared with
// the smaller one's, the best of several runs; a cost a key that grows with
// the size multiplies the ratio by the size factor. The test runs alone (no
// t.Parallel) and the smaller map is large enough (4096 keys) that its time
// is not lost in timer and scheduler noise: at 1024 keys a coverage run on a
// shared CI runner measured 47µs and tipped the ratio over the bound without
// any change to omap.
//
// The two sizes are measured in alternating rounds, not one after the
// other: on a CI runner whose cores the other packages' test binaries share,
// a busy stretch that covered every run of one size and none of the other
// moved the ratio past the bound. Interleaved, a busy stretch slows both
// sizes' runs within it and the best of each comes from the quiet rounds.
// The collector is off while a map is deleted: filling the larger map
// allocates enough to start a cycle that would otherwise mark concurrently
// with the deletions being timed.
func TestOmap_N3Disc2(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	once := func(n int) time.Duration {
		o := newOmap[int, int]()
		for i := range n {
			o.set(i, i)
		}
		runtime.GC()
		start := time.Now()
		for i := n - 1; i >= 0; i -= 2 {
			o.del(i)
		}
		for i := 0; i < n; i += 2 {
			o.del(i)
		}
		return time.Since(start)
	}
	const small, factor, rounds = 1 << 12, 16, 7
	ds, dl := time.Duration(1<<62), time.Duration(1<<62)
	for range rounds {
		ds = min(ds, once(small))
		dl = min(dl, once(small*factor))
	}
	if ds <= 0 {
		ds = time.Nanosecond
	}
	if ratio := float64(dl) / float64(ds); ratio > 5*factor {
		t.Fatalf("deleting %d keys took %v, %d keys %v: %.0f× for %d× the keys", small*factor, dl, small, ds, ratio, factor)
	}
}
