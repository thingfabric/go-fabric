// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package topology

import (
	"context"
	"slices"
	"testing"
)

// TestObserversRunInOrder: the observers of a snapshot run in the order
// they were registered; one that registers another or removes a later one
// while they run changes the next telling, not this one.
func TestObserversRunInOrder(t *testing.T) {
	h := newHarness(t, Config{}, router(1, 1024))
	var got []string
	var stopLast func()
	first := true
	on := func(tag string, then func()) func() {
		return h.svc.OnChanged(func(context.Context, Topology) {
			got = append(got, tag)
			then()
		})
	}
	on("a", func() {})
	on("b", func() {
		if first {
			first = false
			stopLast()
			on("new", func() {})
		}
	})
	on("c", func() {})
	stopLast = on("last", func() {})
	h.svc.Snapshot()
	if want := []string{"a", "b", "c", "last"}; !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
	got = nil
	h.set(router(1, 1024), router(2, 1025))
	h.svc.Snapshot()
	if want := []string{"a", "b", "c", "new"}; !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
}

// TestAPanickingObserver: a panic in an observer is logged; it neither
// unwinds the caller, which may be the service's own goroutine, nor keeps
// the graph from the observers after it.
func TestAPanickingObserver(t *testing.T) {
	h := newHarness(t, Config{}, router(1, 1024))
	h.svc.OnChanged(func(context.Context, Topology) { panic("boom") })
	ran := 0
	h.svc.OnChanged(func(context.Context, Topology) { ran++ })
	h.svc.Snapshot()
	h.set(router(1, 1024), router(2, 1025))
	h.svc.Snapshot()
	if ran != 2 {
		t.Fatalf("the observer after it ran %d times, want 2", ran)
	}
}

// TestObserversGetTheConfiguredValues: the observers run under the values
// of [Config].Context, also once it is cancelled; a closed service answers
// a Refresh without telling them.
func TestObserversGetTheConfiguredValues(t *testing.T) {
	type key struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "v"))
	h := newHarness(t, Config{Context: ctx}, router(1, 1024))
	cancel()
	told := 0
	h.svc.OnChanged(func(ctx context.Context, _ Topology) {
		told++
		if ctx.Err() != nil || ctx.Value(key{}) != "v" {
			t.Errorf("told under %v", ctx)
		}
	})
	h.svc.Snapshot()
	h.svc.Close()
	h.set(router(1, 1024), router(2, 1025))
	if got, err := h.svc.Refresh(t.Context()); err != nil || len(got.Nodes) != 2 {
		t.Errorf("a closed service's Refresh lists %d nodes (%v), want 2", len(got.Nodes), err)
	}
	if told != 1 {
		t.Errorf("told %d times, want once", told)
	}
}
