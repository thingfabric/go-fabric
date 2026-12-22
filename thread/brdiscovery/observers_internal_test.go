// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package brdiscovery

import (
	"slices"
	"testing"
)

// TestRegistryObserversRunInOrder: the observers of an event run in the
// order they were registered; one that registers another or removes a later
// one while they run changes the next event, not this one, and an event an
// observer causes is told after the one being told.
func TestRegistryObserversRunInOrder(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	var got []string
	var stopLast func()
	first := true
	on := func(tag string, then func(Event)) func() {
		return r.OnChange(func(e Event) {
			got = append(got, tag+" "+e.Entry.ExtAddress[14:])
			then(e)
		})
	}
	nothing := func(Event) {}
	on("a", nothing)
	on("b", func(Event) {
		if first {
			first = false
			stopLast()
			on("new", nothing)
			stub.discover(t, "2._meshcop._udp.local", txt{"xa": makeXA(2)}, "")
		}
	})
	on("c", nothing)
	stopLast = on("last", nothing)
	stub.discover(t, "1._meshcop._udp.local", txt{"xa": makeXA(1)}, "")
	want := []string{"a 01", "b 01", "c 01", "last 01", "a 02", "b 02", "c 02", "new 02"}
	if !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
}

// TestRegistryEventsBeforeTheFirstObserver: an event nobody observes is
// not kept for the first observer.
func TestRegistryEventsBeforeTheFirstObserver(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	stub.discover(t, "1._meshcop._udp.local", txt{"xa": makeXA(1)}, "")
	var got []EventKind
	r.OnChange(func(e Event) { got = append(got, e.Kind) })
	stub.discover(t, "1._meshcop._udp.local", txt{"xa": makeXA(1)}, "")
	if !slices.Equal(got, []EventKind{EventUpdated}) {
		t.Fatalf("told %v, want the update alone", got)
	}
}

// TestRegistryAPanickingObserver: a panic in an observer unwinds the caller,
// the observers after it do not run, and the registry tells nothing more.
func TestRegistryAPanickingObserver(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	stop := r.OnChange(func(Event) { panic("boom") })
	told := 0
	r.OnChange(func(Event) { told++ })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		stub.discover(t, "1._meshcop._udp.local", txt{"xa": makeXA(1)}, "")
	}()
	stop()
	stub.discover(t, "2._meshcop._udp.local", txt{"xa": makeXA(2)}, "")
	if told != 0 {
		t.Fatalf("told %d events", told)
	}
}
