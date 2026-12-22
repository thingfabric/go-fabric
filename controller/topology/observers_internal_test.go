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

// TestAPanickingObserver: a panic in an observer unwinds the caller; the
// observers after it do not run, and the service still tells the next
// graph.
func TestAPanickingObserver(t *testing.T) {
	h := newHarness(t, Config{}, router(1, 1024))
	stop := h.svc.OnChanged(func(context.Context, Topology) { panic("boom") })
	ran := 0
	h.svc.OnChanged(func(context.Context, Topology) { ran++ })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		h.svc.Snapshot()
	}()
	if ran != 0 {
		t.Fatalf("the observer after it ran %d times", ran)
	}
	stop()
	h.set(router(1, 1024), router(2, 1025))
	h.svc.Snapshot()
	if ran != 1 {
		t.Fatalf("ran %d times, want 1", ran)
	}
}
