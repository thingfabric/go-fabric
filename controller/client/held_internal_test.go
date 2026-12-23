// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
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
	var first atomic.Bool
	st.on(func(op string) error {
		if op == "erase" && first.CompareAndSwap(false, true) {
			close(in)
			<-out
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
		if again, err := r.ForAddress(t.Context(), leaver, ""); err != nil || again == n {
			t.Errorf("ForAddress of the node being erased = %v, %v", again, err)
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

// TestHungRecordWriteHoldsNobody: while a store hangs in one node's own
// write — its record, its ICD registration — the registry's calls for other
// nodes go on, and one that needs that node, or Close, ends with its
// context.
func TestHungRecordWriteHoldsNobody(t *testing.T) {
	t.Parallel()
	for op, write := range map[string]func(n *Node){
		"save record": func(n *Node) { _ = n.updateRecord(context.Background(), func(rec *Record) { rec.DeviceName = "x" }) },
		"save icd": func(n *Node) {
			n.icd.commitMu.Lock()
			w := n.icd.persist(&ICDRegistration{Key: make([]byte, 16), CounterStart: 2})
			n.icd.commitMu.Unlock()
			_ = w.wait(context.Background())
		},
		"save settings": func(n *Node) { _ = n.SetAutoSubscribe(context.Background(), true) },
	} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			_ = n.updateRecord(t.Context(), func(rec *Record) { rec.DeviceIdentifier = "CAFE" })
			in, out := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(out) })
			defer release()
			var hung atomic.Bool
			st.on(func(got string) error {
				if got == op && hung.CompareAndSwap(false, true) {
					close(in)
					<-out
				}
				return nil
			})
			go write(n)
			<-in
			within(t, "a call beside the hung write", func() {
				if _, err := r.ForDevice(t.Context(), device("BEEF", "[fd00::1]:5540"), ""); err != nil {
					t.Errorf("ForDevice = %v", err)
				}
				if _, err := r.ForAddress(t.Context(), exchange.PeerAddress{FabricIndex: 1, NodeID: 0x20}, ""); err != nil {
					t.Errorf("ForAddress = %v", err)
				}
				if got, err := r.ForDevice(shortly(t), device("CAFE"), ""); got != n || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrNotPersisted) {
					t.Errorf("ForDevice of the node itself = %v, %v", got, err)
				}
				if err := r.Close(shortly(t)); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Close = %v", err)
				}
			})
			release()
			if err := r.Close(t.Context()); err != nil {
				t.Fatalf("the second Close = %v", err)
			}
		})
	}
}

// TestCloseWaitsForAFabricOperation: Close ends the context of a
// decommission under way and waits for it, within its own; the node of one
// that was cut is unfinished after a restart.
func TestCloseWaitsForAFabricOperation(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, _ := h.leaving(t)
	told, out := make(chan struct{}), make(chan struct{})
	PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
		close(told)
		<-out
		return Result{}, context.Canceled
	})
	ended := make(chan error, 1)
	go func() { ended <- r.Decommission(context.Background(), n) }()
	<-told
	if err := r.Close(shortly(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v, with the decommission under way", err)
	}
	close(out)
	if err := r.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("Decommission = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the decommission outlived Close")
	}
	h.expectUnfinished(t, h.restarted(t, r))
}

// TestAddressOfADecommissionedNodeIsFree: a node created for the address
// while the former node is deleted keeps its protocol peer.
func TestAddressOfADecommissionedNodeIsFree(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(r *Registry, n *Node) error{
		"decommission": func(r *Registry, n *Node) error { return r.Decommission(context.Background(), n) },
		"erase":        func(r *Registry, _ *Node) error { r.Erase(context.Background()); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			PatchRemoveFabric(r, removalConfirmed)
			var again *Node
			st.on(func(op string) error {
				if op == "erase" && again == nil {
					var err error
					if again, err = r.ForAddress(t.Context(), leaver, ""); err != nil {
						t.Error(err)
					}
				}
				return nil
			})
			within(t, "the delete", func() {
				if err := remove(r, n); err != nil {
					t.Error(err)
				}
			})
			if again == nil || again == n || r.Get(again.ID()) != again {
				t.Fatalf("the address's node is %v", again)
			}
			if p := h.set.Get(leaver); p == nil || p != again.peer() {
				t.Fatal("the new node's peer went with the former node")
			}
		})
	}
}

// TestWhoDropsANodeClosesItsICDClient: of two deletes of one node at a time,
// the one that fails leaves no open client behind.
func TestWhoDropsANodeClosesItsICDClient(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, _ := h.leaving(t)
	was := n.icd.onDeleted()
	n.icd.reopen(was) // a delete that failed beside the one that drops n
	if !h.icdPeer(r) {
		t.Fatal("the client did not reopen")
	}
	if !r.drop(n) || h.icdPeer(r) || n.icd.Registered() {
		t.Fatal("the dropped node's client is open")
	}
}

// hang makes st hang from the first write of op on, until release.
func hang(st *faultStore, op string) (hung <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	st.on(func(got string) error {
		if got == op && first.CompareAndSwap(false, true) {
			close(in)
		}
		if first.Load() {
			<-out
		}
		return nil
	})
	return in, sync.OnceFunc(func() { close(out) })
}

// TestWaitsForAHungStoreEnd: a call that puts a change back, and one without
// a context, waits storeWait for a store that hangs, not for ever; what no
// caller waits for returns at once.
func TestWaitsForAHungStoreEnd(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for name, c := range map[string]struct {
		op string
		do func(r *Registry, n *Node) error
	}{
		"the decommission's note": {"save record", func(r *Registry, n *Node) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
				return Result{}, errors.New("not reached")
			})
			time.AfterFunc(20*time.Millisecond, cancel)
			return r.Decommission(ctx, n)
		}},
		"the default subscription": {"save settings", func(_ *Registry, n *Node) error {
			return n.SetDefaultSubscription(ended, &SubscribeOptions{KeepSubscriptions: true})
		}},
		"the fabric filter": {"save settings", func(_ *Registry, n *Node) error {
			_, err := n.adoptFabricFilter(ended, false)
			return err
		}},
		"the onboarding code": {"save onboarding", func(_ *Registry, n *Node) error {
			return n.storeOnboarding(OnboardingCode{Code: newSecretCode("34970112332"), Source: OnboardingAttached})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			_, release := hang(st, c.op)
			defer release()
			done := make(chan error, 1)
			go func() { done <- c.do(r, n) }()
			for end := time.After(10 * time.Second); ; {
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("no error of a store that hangs")
					}
					return
				case <-end:
					t.Fatal("the call does not return")
				case <-time.After(10 * time.Millisecond):
					h.clock.Advance(storeWait)
				}
			}
		})
	}
	t.Run("an event's number", func(t *testing.T) {
		t.Parallel()
		h := newRegHarness(t)
		_, n, st := h.leaving(t)
		_, release := hang(st, "save settings")
		defer release()
		within(t, "the event's delivery", func() {
			DeliverEvent(n, EventData{Number: 7})
		})
	})
}

// TestErasedNodeHasNoRecord: what still follows an erased node changes
// nothing, so its address stays free.
func TestErasedNodeHasNoRecord(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	st.on(failing("erase"))
	if err := r.Forget(t.Context(), n); err == nil {
		t.Fatal("the delete did not fail")
	}
	if err := n.updateRecord(t.Context(), func(rec *Record) { rec.PeerAddress = &leaver }); err != nil {
		t.Fatal(err)
	}
	if n.IsCommissioned() || r.GetByAddress(leaver) != nil {
		t.Fatal("the erased node has an address")
	}
}

// TestPeerOfAnotherNodeStays: the protocol peer stays with a node that has
// the address, however it came to it.
func TestPeerOfAnotherNodeStays(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	h.seed(t, "other", Record{}, settings{})
	r, n, _ := h.leaving(t)
	if err := r.Get("other").updateRecord(t.Context(), func(rec *Record) { rec.PeerAddress = &leaver }); err != nil {
		t.Fatal(err)
	}
	if err := r.Forget(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if h.set.Get(leaver) == nil {
		t.Fatal("the peer went with the node that had its address before")
	}
}
