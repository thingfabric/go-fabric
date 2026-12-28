// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package brdiscovery

import (
	"slices"
	"testing"
)

// TestSortAddresses: the classes in their order, numeric inside a class,
// each address once.
func TestSortAddresses(t *testing.T) {
	t.Parallel()
	in := addrs("ff05::1", "fe90::1", "fe80::2%eth1", "fe80::2%eth0", "fd00::10", "fd00::9", "fc00::1", "3fff::1", "2001:db8::a", "2001:db8::a", "10.0.0.20", "10.0.0.3")
	want := addrs("10.0.0.3", "10.0.0.20", "2001:db8::a", "3fff::1", "fc00::1", "fd00::9", "fd00::10", "fe80::2%eth0", "fe80::2%eth1", "fe90::1", "ff05::1")
	if got := sortAddresses(in); !slices.Equal(got, want) {
		t.Fatalf("sorted %v, want %v", got, want)
	}
}

// TestRegistryHandsOutCopies: what a caller or an observer does to an
// entry's slices reaches neither the registry nor another observer.
func TestRegistryHandsOutCopies(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	spoil := func(e Entry) { e.Addresses[0], e.Sources[0] = addrs("::")[0], "spoilt" }
	r.OnChange(func(ev Event) { spoil(ev.Entry) })
	stub.setAddresses("Kuche.local", "192.0.2.10")
	stub.discover(t, brMeshcop, txt{"xa": brXA}, "Kuche.local")
	e, _ := r.Get(brXA)
	spoil(e)
	spoil(r.List()[0])
	if e, _ = r.Get(brXA); !slices.Equal(e.Addresses, addrs("192.0.2.10")) || !slices.Equal(e.Sources, []Source{SourceMeshCoP}) {
		t.Fatalf("entry %+v", e)
	}
}

// TestRegistryTargetsAreShared: instances that name one host share one watch
// of it, which ends with the last of them, and a change of the host updates
// the entry of each; an instance without a valid xa has nothing watched.
func TestRegistryTargetsAreShared(t *testing.T) {
	t.Parallel()
	r, stub, _ := newTestRegistry(t)
	h := stub.setAddresses("shared.local", "192.0.2.10")
	stub.discover(t, "noise._meshcop._udp.local", txt{}, "shared.local")
	if len(h.observers) != 0 {
		t.Fatal("an instance without an xa has its target watched")
	}
	stub.discover(t, "a._meshcop._udp.local", txt{"xa": makeXA(1)}, "shared.local")
	stub.discover(t, "b._meshcop._udp.local", txt{"xa": makeXA(2)}, "SHARED.local")
	if len(h.observers) != 1 {
		t.Fatalf("%d watches of one host", len(h.observers))
	}
	updated := map[string]int{}
	r.OnChange(func(ev Event) { updated[ev.Entry.ExtAddress]++ })
	stub.setAddresses("shared.local", "192.0.2.11").emit()
	if updated[makeXA(1)] != 1 || updated[makeXA(2)] != 1 {
		t.Fatalf("updates %v, want one for each entry of the host", updated)
	}
	stub.gone("a._meshcop._udp.local")
	if len(h.observers) != 1 {
		t.Fatal("the watch went with the first of two instances")
	}
	stub.gone("b._meshcop._udp.local")
	if len(h.observers) != 0 {
		t.Fatal("the watch stayed without an instance")
	}
}
