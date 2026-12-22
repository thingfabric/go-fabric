// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// How a node leaves the registry: the order of the steps, what a failing
// step leaves behind, and what a restart finds in the store.

var errStoreDown = errors.New("the store is down")

// faultStore is a store whose writes a test sees, and refuses, by name:
// "erase" for EraseNode, "save <entry>" for a SaveEntries, named by the
// first of its entries.
type faultStore struct {
	Store
	mu     sync.Mutex
	before func(op string) error
}

func (s *faultStore) on(before func(op string) error) {
	s.mu.Lock()
	s.before = before
	s.mu.Unlock()
}

func (s *faultStore) ask(op string) error {
	s.mu.Lock()
	before := s.before
	s.mu.Unlock()
	if before == nil {
		return nil
	}
	return before(op)
}

func (s *faultStore) EraseNode(ctx context.Context, nodeID string) error {
	if err := s.ask("erase"); err != nil {
		return err
	}
	return s.Store.EraseNode(ctx, nodeID)
}

func (s *faultStore) SaveEntries(ctx context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error {
	names := make([]string, 0, len(entries))
	for k := range entries {
		names = append(names, k.Name())
	}
	if err := s.ask("save " + slices.Min(names)); err != nil {
		return err
	}
	return s.Store.SaveEntries(ctx, nodeID, entries)
}

// failing refuses the writes named in ops.
func failing(ops ...string) func(string) error {
	return func(op string) error {
		if slices.Contains(ops, op) {
			return errStoreDown
		}
		return nil
	}
}

var leaver = exchange.PeerAddress{FabricIndex: 1, NodeID: 0x10}

// leaving is a registry with the commissioned node peer1 of address
// leaver: its OperationalCredentials in the image, an ICD registration
// stored and its peer in the fabric's ICD table.
func (h *regHarness) leaving(t *testing.T) (*Registry, *Node, *faultStore) {
	t.Helper()
	h.seed(t, "peer1", commissionedRecord(leaver.NodeID), settings{})
	reg := &ICDRegistration{Key: make([]byte, 16), CounterStart: 1}
	values, err := reg.encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveEntries(t.Context(), "peer1", splitEntry(values, entryICD, entryICDKeys, icdFieldKey, icdFieldPendingKey)); err != nil {
		t.Fatal(err)
	}
	st := &faultStore{Store: h.store}
	r := h.registry(t, func(c *RegistryConfig) { c.Store = st })
	n := r.Get("peer1")
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{clBasicInfo, uint32(opCredsCluster)})
	b.attr(0, opCredsCluster, opCredsAttrCurrentFabricIndex, uintNode(2), 1)
	n.apply(wildcard, &b.r, true)
	if n.opCreds() == nil || !n.icd.Registered() || !h.icdPeer(r) || h.set.Get(leaver) == nil {
		t.Fatal("the node is not the one the case needs")
	}
	return r, n, st
}

// icdPeer reports leaver in the fabric's ICD table.
func (h *regHarness) icdPeer(r *Registry) bool {
	_, ok := r.icdTable(leaver.FabricIndex).PeerFor(leaver.NodeID)
	return ok
}

// restarted is a second registry over the same rows, as after a restart of
// the host: the peers of the first are gone with it.
func (h *regHarness) restarted(t *testing.T, r *Registry) *Registry {
	t.Helper()
	_ = r.Close(t.Context())
	if p := h.set.Get(leaver); p != nil {
		p.Close(t.Context())
	}
	return h.registry(t, nil)
}

// holdStop makes n's stop outlast every context until release is called.
func holdStop(n *Node) (release func()) {
	held, begun := make(chan struct{}), make(chan struct{})
	n.jobs.add(func() { close(begun); <-held })
	<-begun
	return sync.OnceFunc(func() { close(held) })
}

// shortly is a context that ends while a held stop still waits.
func shortly(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func removalConfirmed(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
	return Result{}, &exchange.PeerMessageMissingError{Timeout: time.Second}
}

// TestDeleteNodeStepOrder: the node has left its peer and the ICD table and
// is closed when its rows go; its protocol peer goes after the rows, the
// node leaves the registry after the peer, and only then is it told.
func TestDeleteNodeStepOrder(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	var steps []string
	st.on(func(op string) error {
		if op != "erase" {
			return nil
		}
		steps = append(steps, "erase")
		if !n.isClosing() || h.icdPeer(r) {
			t.Error("the rows go before the node closed and left the ICD table")
		}
		if h.set.Get(leaver) == nil || r.Get("peer1") != n {
			t.Error("the peer or the node is gone before the rows")
		}
		return nil
	})
	r.OnNodeDeleted(func(context.Context, *Node) {
		steps = append(steps, "deleted")
		if h.set.Get(leaver) != nil || r.Size() != 0 {
			t.Error("the node is told before its peer went and it left the registry")
		}
	})
	if err := r.Forget(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(steps, []string{"erase", "deleted"}) {
		t.Fatalf("steps %v", steps)
	}
}

// TestDeleteNodeCloseFailureLeaves: a stop that outlasts the context keeps
// the node and its rows, says nothing, and a second Forget deletes it.
func TestDeleteNodeCloseFailureLeaves(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, _ := h.leaving(t)
	told := 0
	r.OnNodeDeleted(func(context.Context, *Node) { told++ })
	release := holdStop(n)
	defer release()
	if err := r.Forget(shortly(t), n); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Forget = %v", err)
	}
	if ids, _ := h.store.NodeIDs(t.Context()); len(ids) != 1 || r.Get("peer1") != n || told != 0 || !n.IsCommissioned() {
		t.Fatalf("stored %v, size %d, told %d", ids, r.Size(), told)
	}
	release()
	if err := r.Forget(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if ids, _ := h.store.NodeIDs(t.Context()); len(ids) != 0 || r.Size() != 0 || told != 1 {
		t.Fatalf("after the retry: stored %v, size %d, told %d", ids, r.Size(), told)
	}
}

// TestPeerIsDeletedWhenCloseFails: the protocol peer goes whatever the
// teardown did.
func TestPeerIsDeletedWhenCloseFails(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, _ := h.leaving(t)
	defer holdStop(n)()
	if err := r.Forget(shortly(t), n); err == nil {
		t.Fatal("the held stop did not fail the Forget")
	}
	if h.set.Get(leaver) != nil {
		t.Fatal("the protocol peer outlived the failed teardown")
	}
}

// TestDeleteNodeEraseFailureLeavesAndRetries: a store that refuses the
// erase is returned, the node stays, and a second Forget deletes it.
func TestDeleteNodeEraseFailureLeavesAndRetries(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	told := 0
	r.OnNodeDeleted(func(context.Context, *Node) { told++ })
	st.on(failing("erase"))
	if err := r.Forget(t.Context(), n); !errors.Is(err, errStoreDown) {
		t.Fatalf("Forget = %v", err)
	}
	if r.Get("peer1") != n || told != 0 || h.set.Get(leaver) != nil {
		t.Fatalf("size %d, told %d, peer %v", r.Size(), told, h.set.Get(leaver))
	}
	st.on(nil)
	if err := r.Forget(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	if ids, _ := h.store.NodeIDs(t.Context()); len(ids) != 0 || r.Size() != 0 || told != 1 {
		t.Fatalf("after the retry: stored %v, size %d, told %d", ids, r.Size(), told)
	}
}

// TestRestartAfterFailedEraseRestoresTheNode: the rows a Forget could not
// erase are the node after a restart, commissioned as before: Forget does
// not reach the device, which is still on the fabric.
func TestRestartAfterFailedEraseRestoresTheNode(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	st.on(failing("erase"))
	if err := r.Forget(t.Context(), n); err == nil {
		t.Fatal("the refused erase was not returned")
	}
	again := h.restarted(t, r).Get("peer1")
	if again == nil || !again.IsCommissioned() || !again.icd.Registered() {
		t.Fatalf("restored %v", again)
	}
}

// TestDecommissionRetryAfterFailedDelete: the device left and the erase
// failed: the node stays, uncommissioned and closed, a second Decommission
// is refused as for any closed node, and Forget deletes it.
func TestDecommissionRetryAfterFailedDelete(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	defer PatchRemoveFabric(r, removalConfirmed)()
	st.on(failing("erase"))
	if err := r.Decommission(t.Context(), n); !errors.Is(err, errStoreDown) {
		t.Fatalf("Decommission = %v", err)
	}
	if r.Get("peer1") != n || n.IsCommissioned() {
		t.Fatal("the node left the registry, or is commissioned still")
	}
	st.on(nil)
	if err := r.Decommission(t.Context(), n); !errors.Is(err, ErrClosed) {
		t.Fatalf("a second Decommission = %v", err)
	}
	if err := r.Forget(t.Context(), n); err != nil || r.Size() != 0 {
		t.Fatalf("Forget = %v, size %d", err, r.Size())
	}
}

// TestDecommissionSaveFailureThenRestart: the store refuses every write
// after the device left, and the host restarts: the refused saves are
// returned with the refused erase, and the node is not back as commissioned
// on a fabric its device has left.
func TestDecommissionSaveFailureThenRestart(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		st.on(failing("save record", "save icd", "erase"))
		return removalConfirmed(idx, invoke)
	})()
	if err := r.Decommission(t.Context(), n); !errors.Is(err, errStoreDown) || !errors.Is(err, ErrNotPersisted) {
		t.Fatalf("Decommission = %v", err)
	}
	h.expectLeft(t, h.restarted(t, r))
	if !h.logs.has("matter.controller.client.registry.decommission_unfinished") {
		t.Fatal("the unfinished decommission was not logged")
	}
}

// TestDecommissionReturnsARefusedSave: also when the erase that follows
// succeeds.
func TestDecommissionReturnsARefusedSave(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		st.on(failing("save record"))
		return removalConfirmed(idx, invoke)
	})()
	if err := r.Decommission(t.Context(), n); !errors.Is(err, ErrNotPersisted) || r.Size() != 0 {
		t.Fatalf("Decommission = %v, size %d", err, r.Size())
	}
}

// TestDecommissionNeedsItsNoteStored: a store that cannot note the removal
// stops the decommission before the device is told; the node stays as it
// was, and the next attempt succeeds.
func TestDecommissionNeedsItsNoteStored(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	told := 0
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		told++
		return removalConfirmed(idx, invoke)
	})()
	st.on(failing("save record"))
	if err := r.Decommission(t.Context(), n); !errors.Is(err, ErrNotPersisted) || told != 0 {
		t.Fatalf("Decommission = %v, the device told %d times", err, told)
	}
	if !n.IsCommissioned() || !n.icd.Registered() || r.Get("peer1") != n {
		t.Fatal("the refused decommission changed the node")
	}
	st.on(nil)
	if err := r.Decommission(t.Context(), n); err != nil || told != 1 || r.Size() != 0 {
		t.Fatalf("the next attempt = %v, told %d, size %d", err, told, r.Size())
	}
}

// TestRefusedDecommissionKeepsTheNode: a removal the device did not confirm
// leaves the node commissioned, after a restart as well.
func TestRefusedDecommissionKeepsTheNode(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, _ := h.leaving(t)
	refused := errors.New("not reached")
	defer PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
		return Result{}, refused
	})()
	if err := r.Decommission(t.Context(), n); !errors.Is(err, refused) || !n.IsCommissioned() {
		t.Fatalf("Decommission = %v, commissioned %v", err, n.IsCommissioned())
	}
	if again := h.restarted(t, r).Get("peer1"); again == nil || !again.IsCommissioned() || !again.icd.Registered() {
		t.Fatalf("restored %v", again)
	}
}

// TestDecommissionRestartBetweenAnyTwoSteps: the rows as they are before
// and after each write of a decommission, and while the device is told,
// each started from: until the note of the removal is stored the node is
// back as it was, and from then on it is not commissioned.
func TestDecommissionRestartBetweenAnyTwoSteps(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	type instant struct {
		after string
		rows  *MemoryStore
	}
	var instants []instant
	keep := func(after string) { instants = append(instants, instant{after, copyRows(t, h.store)}) }
	st.on(func(op string) error { keep("before " + op); return nil })
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		keep("the device told")
		return removalConfirmed(idx, invoke)
	})()
	if err := r.Decommission(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	keep("the end")
	told := false
	steps := make([]string, 0, len(instants))
	for i, at := range instants {
		steps = append(steps, at.after)
		told = told || at.after == "the device told"
		h.store = at.rows
		restarted := h.registry(t, nil)
		switch {
		case i == 0:
			if again := restarted.Get("peer1"); again == nil || !again.IsCommissioned() || !again.icd.Registered() {
				t.Errorf("%s: restored %v", at.after, again)
			}
		case told:
			h.expectLeft(t, restarted)
		default:
			t.Errorf("a second write before the device was told: %v", steps)
		}
		_ = restarted.Close(t.Context())
		if p := h.set.Get(leaver); p != nil {
			p.Close(t.Context())
		}
		if t.Failed() {
			t.Fatalf("restarted at: %s", at.after)
		}
	}
	if want := []string{"before save record", "the device told", "before save record", "before save icd", "before erase", "the end"}; !slices.Equal(steps, want) {
		t.Fatalf("steps %v, want %v", steps, want)
	}
}

// expectLeft fails unless r holds peer1 uncommissioned, or not at all, with
// nothing left of its peer.
func (h *regHarness) expectLeft(t *testing.T, r *Registry) {
	t.Helper()
	if again := r.Get("peer1"); again != nil && (again.IsCommissioned() || again.icd.Registered() || again.LoadError() != nil) {
		t.Errorf("the node is back: commissioned %v, ICD registered %v, load error %v", again.IsCommissioned(), again.icd.Registered(), again.LoadError())
	}
	if h.icdPeer(r) || h.set.Get(leaver) != nil || r.GetByAddress(leaver) != nil {
		t.Error("the peer of the former address is back")
	}
}

// copyRows is a store with peer1's rows of st.
func copyRows(t *testing.T, st *MemoryStore) *MemoryStore {
	t.Helper()
	out := &MemoryStore{}
	eps, err := st.Load(t.Context(), "peer1")
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range eps {
		for _, c := range ep.Clusters {
			if err := out.Save(t.Context(), "peer1", ep.Number, c.ID, c.Values, c.Version); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, k := range []store.SettingKey{entrySettings, entryRecord, entryICD, entryICDKeys} {
		fields, err := st.LoadEntry(t.Context(), "peer1", k)
		if err != nil {
			t.Fatal(err)
		}
		if len(fields) == 0 {
			continue
		}
		if err := out.SaveEntries(t.Context(), "peer1", map[store.SettingKey]entryFields{k: fields}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestICDReopensWhenTheDeleteFails: a node the registry keeps because a
// step of its delete failed takes its peer's Check-Ins as before; the
// delete that succeeds takes the peer out for good.
func TestICDReopensWhenTheDeleteFails(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"close", "erase"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			ctx, release := t.Context(), func() {}
			if step == "close" {
				ctx, release = shortly(t), holdStop(n)
			} else {
				st.on(failing("erase"))
			}
			defer release()
			if err := r.Forget(ctx, n); err == nil {
				t.Fatal("the delete did not fail")
			}
			if !h.icdPeer(r) || !n.icd.Registered() || n.icd.lifetime().Err() != nil {
				t.Fatalf("peer in the table %v, registered %v", h.icdPeer(r), n.icd.Registered())
			}
			release()
			st.on(nil)
			if err := r.Forget(t.Context(), n); err != nil || h.icdPeer(r) || n.icd.Registered() {
				t.Fatalf("the retry: %v, peer in the table %v", err, h.icdPeer(r))
			}
		})
	}
}

// TestEraseDropsANodeItCannotDelete: Erase drops the node all the same,
// tells it, and leaves its rows.
func TestEraseDropsANodeItCannotDelete(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, _, st := h.leaving(t)
	told := 0
	r.OnNodeDeleted(func(context.Context, *Node) { told++ })
	st.on(failing("erase"))
	r.Erase(t.Context())
	if ids, _ := h.store.NodeIDs(t.Context()); len(ids) != 1 || r.Size() != 0 || told != 1 || h.icdPeer(r) {
		t.Fatalf("stored %v, size %d, told %d", ids, r.Size(), told)
	}
	if !h.logs.has("matter.controller.client.registry.delete_failed") {
		t.Fatal("the failed delete was not logged")
	}
}

// TestCullGoesOnAfterAFailure: of two expired nodes the store refuses to
// erase, one round of the cull tries both.
func TestCullGoesOnAfterAFailure(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	st := &faultStore{Store: h.store}
	h.seed(t, "peer1", Record{Addresses: []NetworkAddress{}}, settings{})
	h.seed(t, "peer2", Record{Addresses: []NetworkAddress{}}, settings{})
	r := h.registry(t, func(c *RegistryConfig) { c.Store = st })
	tried := 0
	st.on(func(op string) error {
		if op == "erase" {
			tried++
			return errStoreDown
		}
		return nil
	})
	h.tick()
	if tried != 2 || r.Size() != 2 || !h.logs.has("matter.controller.client.registry.cull_failed") {
		t.Fatalf("tried %d, size %d", tried, r.Size())
	}
}

// TestConnectionStateTransitionsInOrder: transitions a hook causes are
// told after the one it is told of, each hook the state it announces.
func TestConnectionStateTransitionsInOrder(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	var got []ConnectionState
	inside := false
	n.OnConnectionStateChanged(func(_ context.Context, s ConnectionState) {
		if inside {
			t.Error("a transition was told inside another's hook")
		}
		inside = true
		got = append(got, s)
		if len(got) == 1 {
			for _, offline := range []bool{true, false} {
				n.mu.Lock()
				n.started, n.likelyOffline = !offline, false
				n.mu.Unlock()
				n.recompute()
			}
		}
		inside = false
	})
	n.mu.Lock()
	n.started = true
	n.mu.Unlock()
	n.recompute()
	if want := []ConnectionState{Reconnecting, Disconnected, Reconnecting}; !slices.Equal(got, want) {
		t.Fatalf("told %v, want %v", got, want)
	}
}
