// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ordered_test

import (
	"runtime"
	"runtime/debug"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/ordered"
)

func keys(m *ordered.Map[string, int]) []string { return slices.Collect(m.Keys()) }

func TestMapKeepsTheOrderOfTheFirstSet(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	for i, k := range []string{"c", "a", "b"} {
		m.Set(k, i)
	}
	m.Set("a", 9)
	if got, want := keys(&m), []string{"c", "a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	if got, want := slices.Collect(m.Values()), []int{0, 9, 2}; !slices.Equal(got, want) {
		t.Fatalf("values %v, want %v", got, want)
	}
	if v, ok := m.Delete("c"); !ok || v != 0 {
		t.Fatalf("Delete = %d, %v", v, ok)
	}
	m.Set("c", 3)
	if got, want := keys(&m), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v after a delete and a set, want %v", got, want)
	}
	if v, ok := m.Get("c"); !ok || v != 3 || !m.Has("b") || m.Len() != 3 {
		t.Fatalf("Get %d, %v; Len %d", v, ok, m.Len())
	}
}

func TestZeroMapIsEmpty(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	if _, ok := m.Get("a"); ok || m.Has("a") || m.Len() != 0 || len(keys(&m)) != 0 {
		t.Fatal("the zero map holds something")
	}
	if _, ok := m.Delete("a"); ok {
		t.Fatal("the zero map deleted something")
	}
}

// TestMapMayChangeInTheLoop: the loop leaves out what was deleted before its
// turn, a key set again included, and what was added.
func TestMapMayChangeInTheLoop(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	for _, k := range []string{"a", "b", "c", "d"} {
		m.Set(k, 1)
	}
	var seen []string
	for k, v := range m.All() {
		seen = append(seen, k)
		if k == "a" {
			m.Delete("a")
			m.Delete("b")
			m.Delete("c")
			m.Set("c", 1)
			m.Set("d", 2)
			m.Set("e", 1)
		}
		if k == "d" && v != 2 {
			t.Errorf("d = %d, want the value set meanwhile", v)
		}
	}
	if want := []string{"a", "d"}; !slices.Equal(seen, want) {
		t.Fatalf("seen %v, want %v", seen, want)
	}
	if got, want := keys(&m), []string{"d", "c", "e"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	for range m.All() {
		break
	}
	for range m.Keys() {
		break
	}
	for range m.Values() {
		break
	}
}

func TestCloneIsItsOwnMap(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	m.Set("b", 1)
	m.Set("a", 2)
	c := m.Clone()
	c.Delete("b")
	c.Set("z", 3)
	if got := keys(&m); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("the clone changed the map: %v", got)
	}
	if got := keys(c); !slices.Equal(got, []string{"a", "z"}) {
		t.Fatalf("clone %v", got)
	}
}

func TestFirstAndClear(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	if k, v, ok := m.First(); ok || k != "" || v != 0 {
		t.Fatalf("First of an empty map: %q %d %v", k, v, ok)
	}
	for i, k := range []string{"c", "a", "b"} {
		m.Set(k, i)
	}
	m.Set("c", 7)
	var got []string
	for {
		k, _, ok := m.First()
		if !ok {
			break
		}
		got = append(got, k)
		m.Delete(k)
		if k == "a" {
			m.Set("d", 1) // a queue may grow while it is drained
		}
	}
	if want := []string{"c", "a", "b", "d"}; !slices.Equal(got, want) {
		t.Fatalf("drained %v, want %v", got, want)
	}
	m.Set("x", 1)
	m.Set("y", 2)
	for range m.All() {
		m.Clear() // the loop ends: the map holds nothing more
	}
	if m.Len() != 0 || m.Has("x") {
		t.Fatal("Clear kept an entry")
	}
	m.Set("z", 3)
	if k, v, ok := m.First(); !ok || k != "z" || v != 3 {
		t.Fatalf("First after Clear: %q %d %v", k, v, ok)
	}
}

// TestDeleteCostsTheSameWhateverTheSize: deleting every key costs about as much a key
// whatever the map's size. The time of the larger map is compared with the smaller one's, the
// best of several runs; a cost a key that grows with the size multiplies the ratio by the
// size factor. The test runs alone (no t.Parallel) and the smaller map is large enough (4096
// keys) that its time is not lost in timer and scheduler noise: at 1024 keys a coverage run
// on a shared CI runner measured 47µs and tipped the ratio over the bound without any change
// to the map.
//
// The two sizes are measured in alternating rounds, not one after the
// other: on a CI runner whose cores the other packages' test binaries share,
// a busy stretch that covered every run of one size and none of the other
// moved the ratio past the bound. Interleaved, a busy stretch slows both
// sizes' runs within it and the best of each comes from the quiet rounds.
// Each run is timed in stretches of the smaller map's length, and the best
// of every stretch is summed: timed as a whole, the larger map's run is
// factor times as long and needs a quiet moment as long, which a loaded
// runner did not give it in seven rounds (94× on 2026-12-29).
// The collector is off while a map is deleted: filling the larger map
// allocates enough to start a cycle that would otherwise mark concurrently
// with the deletions being timed.
func TestDeleteCostsTheSameWhateverTheSize(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	const small, factor, rounds = 1 << 12, 16, 7
	// once deletes every key of a map of n and lowers best, one entry a
	// stretch of small deletions, to what this run took.
	once := func(n int, best []time.Duration) {
		var m ordered.Map[int, int]
		for i := range n {
			m.Set(i, i)
		}
		runtime.GC()
		for s := range best {
			start := time.Now()
			for d := s * small; d < (s+1)*small; d++ {
				// The odd keys from the end, then the even ones from the start.
				if k := n - 1 - 2*d; k >= 0 {
					m.Delete(k)
				} else {
					m.Delete(2*d - n)
				}
			}
			best[s] = min(best[s], time.Since(start))
		}
		if m.Len() != 0 {
			t.Fatalf("%d of %d keys left", m.Len(), n)
		}
	}
	unmeasured := func(stretches int) []time.Duration {
		return slices.Repeat([]time.Duration{1 << 62}, stretches)
	}
	smaller, larger := unmeasured(1), unmeasured(factor)
	for range rounds {
		once(small, smaller)
		once(small*factor, larger)
	}
	ds, dl := max(smaller[0], time.Nanosecond), time.Duration(0)
	for _, d := range larger {
		dl += d
	}
	if ratio := float64(dl) / float64(ds); ratio > 5*factor {
		t.Fatalf("deleting %d keys took %v, %d keys %v: %.0f× for %d× the keys", small*factor, dl, small, ds, ratio, factor)
	}
}
