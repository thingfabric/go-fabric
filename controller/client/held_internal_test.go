// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// within fails the test when fn does not return: the bound names the
// failure only.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s does not return", what)
	}
}

// hungErase makes st hang in its first EraseNode until release; hung is
// closed once it does.
func hungErase(st *faultStore) (hung <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	st.on(func(op string) error {
		if op == "erase" {
			once.Do(func() { close(in); <-out })
		}
		return nil
	})
	return in, sync.OnceFunc(func() { close(out) })
}

// TestRegistryOperationsWaitOnContext: while a store hangs in the erase of
// one node, the registry's other calls go on, one that has to wait for that
// node ends with its context, and so does Close.
func TestRegistryOperationsWaitOnContext(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer2", Record{DeviceIdentifier: "CAFE", Addresses: []NetworkAddress{}}, settings{})
	r, n, st := h.leaving(t)
	hung, release := hungErase(st)
	defer release()
	erased := make(chan struct{})
	go func() { r.Erase(context.Background()); close(erased) }()
	defer func() { release(); <-erased }()
	<-hung // peer1, the first node
	within(t, "a call beside the hung store", func() {
		if _, err := r.ForDevice(t.Context(), device("BEEF", "[fd00::1]:5540"), ""); err != nil {
			t.Errorf("ForDevice = %v", err)
		}
		other := exchange.PeerAddress{FabricIndex: 1, NodeID: 0x20}
		if _, err := r.ForAddress(t.Context(), other, ""); err != nil {
			t.Errorf("ForAddress = %v", err)
		}
		if err := r.Commission(t.Context(), n, CommissionOptions{}); !errors.Is(err, ErrClosed) {
			t.Errorf("Commission of the node being erased = %v", err)
		}
		// The address's protocol peer goes with the node.
		if _, err := r.ForAddress(shortly(t), leaver, ""); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("ForAddress of the node being erased = %v", err)
		}
		if err := r.Close(shortly(t)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Close = %v", err)
		}
	})
}

// TestObserversDuringEraseCanCallTheRegistry: the observers of a removal
// the registry decides — Erase, the cull — run with nothing of the
// registry held.
func TestObserversDuringEraseCanCallTheRegistry(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(h *regHarness, r *Registry){
		"erase": func(_ *regHarness, r *Registry) { r.Erase(context.Background()) },
		"cull":  func(h *regHarness, _ *Registry) { h.tick() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			h.seed(t, "peer1", Record{DeviceIdentifier: "CAFE", Addresses: []NetworkAddress{}}, settings{})
			r := h.registry(t, nil)
			var again *Node
			first := true
			r.OnNodeDeleted(func(ctx context.Context, n *Node) {
				if !first {
					return
				}
				first = false
				if err := r.Decommission(ctx, n); !errors.Is(err, ErrClosed) {
					t.Errorf("Decommission = %v", err)
				}
				var err error
				if again, err = r.ForDevice(ctx, device("CAFE", "[fd00::1]:5540"), ""); err != nil {
					t.Errorf("ForDevice = %v", err)
				}
				if _, err := r.ForAddress(ctx, leaver, ""); err != nil {
					t.Errorf("ForAddress = %v", err)
				}
				if err := r.Forget(ctx, again); err != nil {
					t.Errorf("Forget = %v", err)
				}
			})
			within(t, "the removal", func() { remove(h, r) })
			if again == nil || again.ID() == "peer1" {
				t.Fatalf("the device's node is %v", again)
			}
		})
	}
}

// TestForDeviceCreatesOneNode: however many look for a device, or an
// address, at a time, one node is created for it.
func TestForDeviceCreatesOneNode(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r := h.registry(t, nil)
	const callers = 16
	nodes := make(chan *Node, 2*callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			n, err := r.ForDevice(t.Context(), device("CAFE", "[fd00::1]:5540"), "")
			if err != nil {
				t.Error(err)
			}
			nodes <- n
		})
		wg.Go(func() {
			if _, err := r.ForAddress(t.Context(), leaver, ""); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(nodes)
	first := <-nodes
	for n := range nodes {
		if n != first {
			t.Fatal("two nodes for one device")
		}
	}
	if r.Size() != 2 {
		t.Fatalf("%d nodes, want one for the device and one for the address", r.Size())
	}
}

// TestSightingDuringTheCullsLook: a device sighted while the cull looks at
// its expired node waits for the answer: the node is gone and a new one is
// created, never the one being deleted.
func TestSightingDuringTheCullsLook(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "peer1", Record{DeviceIdentifier: "CAFE", Addresses: []NetworkAddress{}}, settings{})
	r := h.registry(t, nil)
	e := r.entries()[0]
	release := r.claimIdle(e)
	if release == nil {
		t.Fatal("the cull does not get the idle node")
	}
	if r.claimIdle(e) != nil {
		t.Fatal("two removals of one node")
	}
	if _, err := r.ForDevice(shortly(t), device("CAFE"), ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ForDevice during the look = %v", err)
	}
	if err := r.Commission(shortly(t), e.node, CommissionOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Commission during the look = %v", err)
	}
	r.decide(e)
	n, err := r.ForDevice(t.Context(), device("CAFE"), "")
	if err != nil || n == e.node {
		t.Fatalf("ForDevice after the decision = %v, %v", n, err)
	}
	release()
	if got, err := r.ForDevice(t.Context(), device("CAFE"), ""); err != nil || got != e.node {
		t.Fatalf("ForDevice after the look left the node = %v, %v", got, err)
	}
}

// TestUnexpired: a commissioned node keeps what is fresh, and a record with
// nothing to drop is left as it is.
func TestUnexpired(t *testing.T) {
	t.Parallel()
	now := clocktest.New(time.UnixMilli(1_900_000_000_000)).Now()
	old := NetworkAddress{Port: 1, TTL: time.Second, DiscoveredAt: now.Add(-time.Hour)}
	fresh := NetworkAddress{Port: 2, TTL: time.Hour, DiscoveredAt: now}
	rec := commissionedRecord(1)
	rec.Addresses = []NetworkAddress{old, old, fresh}
	if kept, expired := unexpired(rec, now); expired || len(kept) != 1 || kept[0].Port != 2 {
		t.Fatalf("kept %v, expired %v", kept, expired)
	}
	rec.Addresses = []NetworkAddress{fresh, fresh}
	if kept, expired := unexpired(rec, now); expired || kept != nil {
		t.Fatalf("kept %v, expired %v of a record with nothing to drop", kept, expired)
	}
}
