// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"errors"
	"runtime"
	"sync"
	"testing"
)

// TestGetByAddressFollowsTheRecord: a node is found by the address its record
// has now — given, changed, taken away, and gone with the node — and of two
// nodes with one address the one that joined first.
func TestGetByAddressFollowsTheRecord(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	for _, id := range []string{"peer1", "peer2"} {
		h.seed(t, id, Record{}, settings{})
	}
	r := h.registry(t, nil)
	first, second := r.Get("peer1"), r.Get("peer2")
	a, b := PeerAddress{FabricIndex: 1, NodeID: 0x31}, PeerAddress{FabricIndex: 1, NodeID: 0x32}
	give := func(n *Node, addr *PeerAddress) {
		t.Helper()
		if err := n.updateRecord(t.Context(), func(rec *Record) { rec.PeerAddress = addr }); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, atA, atB *Node) {
		t.Helper()
		if gotA, gotB := r.GetByAddress(a), r.GetByAddress(b); gotA != atA || gotB != atB {
			t.Fatalf("%s: %v and %v, want %v and %v", when, gotA, gotB, atA, atB)
		}
	}
	want("before", nil, nil)
	give(second, &a)
	want("the second has a", second, nil)
	give(first, &a)
	want("both have a", first, nil)
	give(first, &b)
	want("the first moved to b", second, first)
	give(second, nil)
	want("the second has none", nil, first)
	give(second, &b)
	want("both have b", nil, first)
	if err := r.Forget(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	want("the first is gone", nil, second)
	give(first, &a)
	want("a node that is gone stays out", nil, second)
}

// TestGetByAddressWhileAddressesChange: the look-up runs beside the records'
// changes, and at their end finds what they say.
func TestGetByAddressWhileAddressesChange(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	ids := []string{"peer1", "peer2", "peer3"}
	for _, id := range ids {
		h.seed(t, id, Record{}, settings{})
	}
	r := h.registry(t, nil)
	var wg sync.WaitGroup
	for i, id := range ids {
		n, own := r.Get(id), PeerAddress{FabricIndex: 1, NodeID: 0x41}
		for range i {
			own.NodeID++
		}
		wg.Go(func() {
			for range 50 {
				_ = n.updateRecord(t.Context(), func(rec *Record) { rec.PeerAddress = nil })
				_ = n.updateRecord(t.Context(), func(rec *Record) { rec.PeerAddress = &own })
				if got := r.GetByAddress(own); got != n {
					t.Errorf("%v at its address, want %s", got, n.ID())
				}
			}
		})
	}
	wg.Wait()
}

// TestNodeDroppedWhileItJoins: a node that is dropped between its entry in the
// table and its entry in the index does not stay in the index.
func TestNodeDroppedWhileItJoins(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r := h.registry(t, nil)
	addr := PeerAddress{FabricIndex: 1, NodeID: 0x51}
	joining, err := r.unavailable(t.Context(), "joining", &addr, errors.New("not loaded"))
	if err != nil {
		t.Fatal(err)
	}
	n := joining.node
	n.mu.Lock() // holds add before the index, which reads the address
	added := make(chan struct{})
	go func() { defer close(added); r.add(joining) }()
	for r.Get("joining") == nil {
		runtime.Gosched()
	}
	dropped := r.drop(n)
	n.mu.Unlock()
	<-added
	if !dropped || r.Get("joining") != nil || r.GetByAddress(addr) != nil || len(r.addresses.members) != 0 {
		t.Fatalf("dropped %v: by id %v, by address %v, %d in the index; want it gone", dropped, r.Get("joining"), r.GetByAddress(addr), len(r.addresses.members))
	}
}
