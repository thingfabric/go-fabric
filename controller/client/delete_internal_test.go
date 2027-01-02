// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd/checkin"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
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
// returned with the refused erase, and the node is back as one whose
// decommission is unfinished, not driven.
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
	h.expectUnfinished(t, h.restarted(t, r))
	if !h.logs.has("matter.controller.client.registry.decommission_unfinished") {
		t.Fatal("the unfinished decommission was not logged")
	}
}

// TestDecommissionThatErasedTheRowsSucceeds: a save the store refused before
// the erase it accepted leaves nothing unsaved.
func TestDecommissionThatErasedTheRowsSucceeds(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		st.on(failing("save record"))
		return removalConfirmed(idx, invoke)
	})()
	if err := r.Decommission(t.Context(), n); err != nil || r.Size() != 0 {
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
	if err := r.Decommission(t.Context(), n); !errors.Is(err, ErrStoreRefused) || errors.Is(err, ErrNotPersisted) || told != 0 {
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

// TestDecommissionRestartBetweenAnyTwoSteps: a host that stops before or
// after any write of a decommission, or while the device is told, finds the
// node as what it is known to be: commissioned until the note of the
// removal is stored, unfinished until the outcome is, then not
// commissioned, then gone.
func TestDecommissionRestartBetweenAnyTwoSteps(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	type instant struct {
		at   string
		rows *MemoryStore
	}
	var instants []instant
	keep := func(at string) { instants = append(instants, instant{at, copyRows(t, h.store)}) }
	st.on(func(op string) error { keep("before " + op); return nil })
	defer PatchRemoveFabric(r, func(idx datatype.FabricIndex, invoke func(datatype.FabricIndex) (Result, error)) (Result, error) {
		keep("the device told")
		return removalConfirmed(idx, invoke)
	})()
	if err := r.Decommission(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	keep("the end")
	unfinished := func(t *testing.T, r *Registry) { t.Helper(); h.expectUnfinished(t, r) }
	left := h.expectLeft
	want := []struct {
		at    string
		check func(t *testing.T, r *Registry)
	}{
		{"before save record", func(t *testing.T, r *Registry) {
			t.Helper()
			if again := r.Get("peer1"); again == nil || !again.IsCommissioned() || !again.icd.Registered() || again.DecommissionUnfinished() {
				t.Errorf("restored %v", again)
			}
		}},
		{"the device told", unfinished},
		{"before save record", unfinished},
		{"before save icd", left},
		{"before erase", left},
		{"the end", func(t *testing.T, r *Registry) {
			t.Helper()
			if r.Size() != 0 {
				t.Errorf("%d nodes", r.Size())
			}
			h.expectLeft(t, r)
		}},
	}
	if len(instants) != len(want) {
		t.Fatalf("%d instants, want %d", len(instants), len(want))
	}
	for i, w := range want {
		if instants[i].at != w.at {
			t.Fatalf("instant %d is %q, want %q", i, instants[i].at, w.at)
		}
		h.store = instants[i].rows
		restarted := h.registry(t, nil)
		w.check(t, restarted)
		_ = restarted.Close(t.Context())
		if p := h.set.Get(leaver); p != nil {
			p.Close(t.Context())
		}
		if t.Failed() {
			t.Fatalf("restarted at %d, %s", i, w.at)
		}
	}
}

// expectLeft fails unless r holds peer1 uncommissioned, or not at all, with
// nothing left of its peer.
func (h *regHarness) expectLeft(t *testing.T, r *Registry) {
	t.Helper()
	if again := r.Get("peer1"); again != nil && (again.IsCommissioned() || again.icd.Registered() || again.LoadError() != nil || again.DecommissionUnfinished()) {
		t.Errorf("the node is back: commissioned %v, ICD registered %v, load error %v", again.IsCommissioned(), again.icd.Registered(), again.LoadError())
	}
	if h.icdPeer(r) || h.set.Get(leaver) != nil || r.GetByAddress(leaver) != nil {
		t.Error("the peer of the former address is back")
	}
}

// expectUnfinished fails unless r holds peer1 commissioned and bound, its
// decommission unfinished.
func (h *regHarness) expectUnfinished(t *testing.T, r *Registry) *Node {
	t.Helper()
	n := r.Get("peer1")
	if n == nil || !n.IsCommissioned() || !n.DecommissionUnfinished() || !n.icd.Registered() {
		t.Fatalf("restored %v", n)
	}
	if r.GetByAddress(leaver) != n || n.peer() == nil || n.peer() != h.set.Get(leaver) || !slices.Contains(r.UnfinishedDecommissions(), n) {
		t.Error("the node lost its address or its peer, or is not listed")
	}
	return n
}

// unfinished is a registry restarted while the device was told to go.
func (h *regHarness) unfinished(t *testing.T) (*Registry, *Node, *faultStore) {
	t.Helper()
	r, n, _ := h.leaving(t)
	if err := n.updateRecord(t.Context(), func(rec *Record) { rec.leaving = true }); err != nil {
		t.Fatal(err)
	}
	_ = r.Close(t.Context())
	h.set.Get(leaver).Close(t.Context())
	st := &faultStore{Store: h.store}
	r = h.registry(t, func(c *RegistryConfig) { c.Store, c.AutoStart = st, true })
	return r, h.expectUnfinished(t, r), st
}

// TestUnfinishedDecommissionIsTheHosts: the registry does not start such a
// node; the host decommissions it again, forgets it, or takes the removal
// back, and an attempt that fails leaves it unfinished.
func TestUnfinishedDecommissionIsTheHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("not started", func(t *testing.T) {
		t.Parallel()
		h := newRegHarness(t)
		r, n, _ := h.unfinished(t)
		if err := r.Start(ctx); err != nil || n.isStarted() {
			t.Fatalf("Start = %v, started %v", err, n.isStarted())
		}
		if !h.logs.has("matter.controller.client.registry.not_started") {
			t.Fatal("the skipped node was not logged")
		}
	})
	t.Run("decommissioned again", func(t *testing.T) {
		t.Parallel()
		h := newRegHarness(t)
		r, n, _ := h.unfinished(t)
		unreachable := errors.New("not reached")
		PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
			return Result{}, unreachable
		})
		if err := r.Decommission(ctx, n); !errors.Is(err, unreachable) || !n.DecommissionUnfinished() {
			t.Fatalf("Decommission = %v, unfinished %v", err, n.DecommissionUnfinished())
		}
		PatchRemoveFabric(r, removalConfirmed)
		if err := r.Decommission(ctx, n); err != nil || r.Size() != 0 {
			t.Fatalf("Decommission = %v, size %d", err, r.Size())
		}
	})
	t.Run("forgotten", func(t *testing.T) {
		t.Parallel()
		h := newRegHarness(t)
		r, n, _ := h.unfinished(t)
		if err := r.Forget(ctx, n); err != nil || r.Size() != 0 {
			t.Fatalf("Forget = %v, size %d", err, r.Size())
		}
	})
	t.Run("taken back", func(t *testing.T) {
		t.Parallel()
		h := newRegHarness(t)
		r, n, st := h.unfinished(t)
		st.on(failing("save record"))
		if err := r.KeepCommissioned(ctx, n); !errors.Is(err, ErrStoreRefused) || errors.Is(err, ErrNotPersisted) || !n.DecommissionUnfinished() {
			t.Fatalf("KeepCommissioned = %v, unfinished %v", err, n.DecommissionUnfinished())
		}
		st.on(nil)
		if err := r.KeepCommissioned(ctx, n); err != nil || n.DecommissionUnfinished() || len(r.UnfinishedDecommissions()) != 0 {
			t.Fatalf("KeepCommissioned = %v, unfinished %v", err, n.DecommissionUnfinished())
		}
		if again := h.restarted(t, r).Get("peer1"); !again.IsCommissioned() || again.DecommissionUnfinished() {
			t.Fatal("the take-back was not stored")
		}
	})
}

// TestDecommissionNoteAfterAFailure: a decommission that failed leaves the
// node unfinished when the command went out and nothing tells what came of
// it, in the registry and in the store; a refusal leaves it commissioned,
// also when an earlier attempt was unfinished; one that sent nothing leaves
// it as it was.
func TestDecommissionNoteAfterAFailure(t *testing.T) {
	t.Parallel()
	refusal := func(status uint64) Result {
		enc := tlv.NewEncoder()
		operationalcredentials.NocResponse{StatusCode: operationalcredentials.NodeOperationalCertStatusEnum(status)}.EncodeTLV(enc, tlv.AnonymousTag())
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		fields, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		return Result{Command: opCredsCmdNOCResponse, HasFields: true, Fields: fields}
	}
	for name, c := range map[string]struct {
		res Result
		err error
		// after is DecommissionUnfinished after the attempt on a node
		// without the note, again on one with it.
		after, again bool
	}{
		"ctx ended before the answer":    {err: context.DeadlineExceeded, after: true, again: true},
		"never acknowledged":             {err: &exchange.PeerUnresponsiveError{Waited: time.Second}, after: true, again: true},
		"answered without a response":    {res: Result{Status: contract.StatusSuccess}, after: true, again: true},
		"an answer nobody can read":      {err: interaction.ErrUnexpectedMessage, after: true, again: true},
		"a status made on this side":     {err: &StatusError{Status: contract.StatusFailure}, after: true, again: true},
		"refused with a NOC status":      {res: refusal(11)},
		"refused with a command status":  {err: &StatusError{Status: contract.StatusUnsupportedAccess, Received: true}},
		"ctx ended before the command":   {err: &notSentError{context.DeadlineExceeded}, again: true},
		"no session":                     {err: &notSentError{&PeerUnreachableError{}}, again: true},
		"closed before the command":      {err: &notSentError{&exchange.PeerInitiatedCloseError{}}, again: true},
		"lost before the command":        {err: &notSentError{&exchange.PeerMessageMissingError{}}, again: true},
		"given up before the command":    {err: &notSentError{ErrPeerLeft}, again: true},
		"fabric gone before the command": {err: &notSentError{ErrFabricRemoved}, again: true},
	} {
		for _, noted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, noted before %v", name, noted), func(t *testing.T) {
				t.Parallel()
				h := newRegHarness(t)
				r, n, _ := h.leaving(t)
				if err := n.updateRecord(t.Context(), func(rec *Record) { rec.leaving = noted }); err != nil {
					t.Fatal(err)
				}
				PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
					return c.res, c.err
				})
				err := r.Decommission(t.Context(), n)
				var unsent *notSentError
				if err == nil || errors.As(err, &unsent) {
					t.Fatalf("Decommission = %#v", err)
				}
				if cause := errors.Unwrap(c.err); cause != nil && !errors.Is(err, cause) {
					t.Fatalf("Decommission = %v, want %v", err, cause)
				}
				want := c.after
				if noted {
					want = c.again
				}
				if n.DecommissionUnfinished() != want {
					t.Errorf("unfinished %v, want %v", !want, want)
				}
				if again := h.restarted(t, r).Get("peer1"); again == nil || !again.IsCommissioned() || again.DecommissionUnfinished() != want {
					t.Errorf("restored %v, want unfinished %v", again, want)
				}
			})
		}
	}
}

// TestClosedBeforeTheDeviceIsTold: a registry closed while the note of a
// decommission is being stored sends no RemoveFabric and takes the note back,
// so the node is commissioned as before at the next start. One closed while
// the device is told leaves the note (TestCloseWaitsForAFabricOperation).
func TestClosedBeforeTheDeviceIsTold(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	storing, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	st.on(func(string) error {
		first.Do(func() { close(storing); <-release })
		return nil
	})
	PatchRemoveFabric(r, func(datatype.FabricIndex, func(datatype.FabricIndex) (Result, error)) (Result, error) {
		t.Error("RemoveFabric went out")
		return Result{}, context.Canceled
	})
	left, closed := make(chan error, 1), make(chan error, 1)
	go func() { left <- r.Decommission(context.Background(), n) }()
	<-storing
	if !n.DecommissionUnfinished() {
		t.Error("the node does not say so while the note is stored")
	}
	go func() { closed <- r.Close(context.Background()) }()
	for n.DecommissionUnfinished() { // until the note is taken back
		runtime.Gosched()
	}
	close(release)
	if err := <-left; !errors.Is(err, ErrClosed) {
		t.Errorf("Decommission = %v, want ErrClosed", err)
	}
	if err := <-closed; err != nil {
		t.Errorf("Close = %v", err)
	}
	if again := h.restarted(t, r).Get("peer1"); again == nil || !again.IsCommissioned() || again.DecommissionUnfinished() {
		t.Errorf("restored %v", again)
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

// TestICDReopensWhenTheDeleteFails: a node the registry keeps because it did
// not stop takes its peer's Check-Ins as before. One whose rows could not be
// erased does not: it has no record left, so the counters of the Check-Ins
// it took would not be stored.
func TestICDReopensWhenTheDeleteFails(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"close", "erase"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			ctx, release, open := t.Context(), func() {}, step == "close"
			if open {
				ctx, release = shortly(t), holdStop(n)
			} else {
				st.on(failing("erase"))
			}
			defer release()
			if err := r.Forget(ctx, n); err == nil {
				t.Fatal("the delete did not fail")
			}
			if h.icdPeer(r) != open || n.icd.Registered() != open || (n.icd.lifetime().Err() == nil) != open {
				t.Fatalf("peer in the table %v, registered %v, want %v", h.icdPeer(r), n.icd.Registered(), open)
			}
			release()
			st.on(nil)
			if err := r.Forget(t.Context(), n); err != nil || h.icdPeer(r) || n.icd.Registered() {
				t.Fatalf("the retry: %v, peer in the table %v", err, h.icdPeer(r))
			}
		})
	}
}

// TestNoCheckInIsTakenTwiceAcrossARestart: a Check-In is taken once,
// whatever failed between its two arrivals.
func TestNoCheckInIsTakenTwiceAcrossARestart(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(t *testing.T, r *Registry, n *Node, st *faultStore){
		"nothing failed": func(*testing.T, *Registry, *Node, *faultStore) {},
		"the erase failed": func(t *testing.T, r *Registry, n *Node, st *faultStore) {
			t.Helper()
			st.on(failing("erase"))
			if err := r.Forget(t.Context(), n); err == nil {
				t.Fatal("the delete did not fail")
			}
			st.on(nil)
		},
		"the stop failed": func(t *testing.T, r *Registry, n *Node, _ *faultStore) {
			t.Helper()
			release := holdStop(n)
			defer release()
			if err := r.Forget(shortly(t), n); err == nil {
				t.Fatal("the delete did not fail")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegHarness(t)
			r, n, st := h.leaving(t)
			taken := 0
			count := func(context.Context, ICDCheckIn) { taken++ }
			n.icd.OnCheckIn(count)
			for i := range 3 {
				if i == 1 {
					fail(t, r, n, st)
				}
				payload, err := checkin.EncodeICD(make([]byte, 16), 5, 300)
				if err != nil {
					t.Fatal(err)
				}
				if i == 2 {
					r = h.restarted(t, r)
					r.Get("peer1").icd.OnCheckIn(count)
				}
				r.receiveCheckIn(payload)
			}
			if taken != 1 {
				t.Fatalf("one Check-In taken %d times", taken)
			}
		})
	}
}

// TestCheckInDuringAFailedDeleteIsTakenOnce: one that arrives after the
// delete failed is not taken by the node and again after the restart.
func TestCheckInDuringAFailedDeleteIsTakenOnce(t *testing.T) {
	t.Parallel()
	h := newRegHarness(t)
	r, n, st := h.leaving(t)
	st.on(failing("erase"))
	if err := r.Forget(t.Context(), n); err == nil {
		t.Fatal("the delete did not fail")
	}
	payload, err := checkin.EncodeICD(make([]byte, 16), 7, 300)
	if err != nil {
		t.Fatal(err)
	}
	taken := 0
	count := func(context.Context, ICDCheckIn) { taken++ }
	n.icd.OnCheckIn(count)
	r.receiveCheckIn(payload)
	r = h.restarted(t, r)
	r.Get("peer1").icd.OnCheckIn(count)
	r.receiveCheckIn(payload)
	if taken != 1 {
		t.Fatalf("one Check-In taken %d times", taken)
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
