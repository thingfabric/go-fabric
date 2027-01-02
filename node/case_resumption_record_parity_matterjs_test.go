// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

// The CASE responder's resumption record is saved for a session that
// became established, never for one that did not. Ports by meaning — the
// record half — of matter.js
// packages/node/test/node/ServerSubscriptionSessionTest.ts at 2fc8945be,
// :340-383, :423-464, :466-495 and :497-532; the bridge's report of the
// handshake's end is the caseEstablishment completion here. matter.js
// saves after the initiator's Success on a resume and after the Success's
// send on a full handshake, only for an established session
// (packages/protocol/src/session/case/CaseServer.ts:213-226, :339-367 at
// 2fc8945be).

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/bridgeseam"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// failingUpserts is a store whose resumption upserts fail while fail is
// set.
type failingUpserts struct {
	*store.Store
	fail atomic.Bool
}

func (f *failingUpserts) UpsertResumption(ctx context.Context, rec store.ResumptionRecord) error {
	if f.fail.Load() {
		return errors.New("test: upsert refused")
	}
	return f.Store.UpsertResumption(ctx, rec)
}

// recordRig is the node's CASE responder over a store that holds the
// fixture's fabric; each handshake runs on its own adapter, as the
// per-exchange provider builds one.
type recordRig struct {
	fx       caseFabricFixture
	st       *failingUpserts
	sessions *operational.Manager

	mu  sync.Mutex
	est *caseEstablishment
}

func newRecordRig(t *testing.T) *recordRig {
	t.Helper()
	fx := newCaseFabricFixture(t)
	st := &failingUpserts{Store: fabricStore(t, fx)}
	r := &recordRig{fx: fx, st: st, sessions: operational.NewManager()}
	fx.ids.resumptions = st
	fx.ids.testEstablishment = func(e *caseEstablishment) {
		r.mu.Lock()
		r.est = e
		r.mu.Unlock()
	}
	return r
}

func (r *recordRig) adapter(t *testing.T) (*bridge.CaseAdapter, *caseEstablishment) {
	t.Helper()
	a, err := buildCaseAdapter(context.Background(), r.sessions, r.fx.ids, versiontestParameters(), slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return a, r.est
}

// full runs a full handshake up to its Sigma3 and returns the installed
// session's id and the adapter's completion bookkeeping.
func (r *recordRig) full(t *testing.T) (uint16, *caseEstablishment) {
	t.Helper()
	a, est := r.adapter(t)
	initiator, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity: r.fx.peer, Verifier: r.fx.verifier, SessionID: 0x1001,
		PeerNodeID: r.fx.local.NodeID, RootPublicKey: r.fx.root,
	})
	if err != nil {
		t.Fatal(err)
	}
	sigma1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	sigma2Reply, err := a.ProcessSigma1(sigma1)
	sigma2 := sigma2Reply.Payload
	if err != nil {
		t.Fatalf("ProcessSigma1: %v", err)
	}
	sigma3, err := initiator.ProcessSigma2Bytes(sigma2)
	if err != nil {
		t.Fatalf("ProcessSigma2: %v", err)
	}
	if _, err := a.ProcessSigma3(sigma3); err != nil {
		t.Fatalf("ProcessSigma3: %v", err)
	}
	return uint16(bridgeseam.AdapterOf(a).StakedSessionID()), est
}

// resume presents rec in a Sigma1 on a new adapter. It returns the reply's
// opcode and, for a Sigma2_Resume, the installed session's id.
func (r *recordRig) resume(t *testing.T, rec store.ResumptionRecord) (op uint8, id uint16, est *caseEstablishment) {
	t.Helper()
	op, id, est, err := r.tryResume(t, rec)
	if err != nil {
		t.Fatalf("ProcessSigma1 (resume): %v", err)
	}
	return op, id, est
}

// tryResume is resume with the responder's error.
func (r *recordRig) tryResume(t *testing.T, rec store.ResumptionRecord) (op uint8, id uint16, est *caseEstablishment, err error) {
	t.Helper()
	a, est := r.adapter(t)
	initiator, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
		Identity: r.fx.peer, Verifier: r.fx.verifier, SessionID: 0x1002,
		PeerNodeID: r.fx.local.NodeID, RootPublicKey: r.fx.root,
		Resumption: &sigma.ResumptionRecord{
			SharedSecret: rec.SharedSecret, ResumptionID: rec.ResumptionID,
			FabricIndex: rec.FabricIndex, PeerNodeID: r.fx.local.NodeID, PeerCATs: rec.CASEAuthTags,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sigma1, err := initiator.GenerateSigma1()
	if err != nil {
		t.Fatal(err)
	}
	reply, err := a.ProcessSigma1(sigma1)
	op = uint8(reply.Opcode)
	if err != nil {
		return op, 0, est, err
	}
	if mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
		return op, 0, est, nil
	}
	return op, uint16(bridgeseam.AdapterOf(a).StakedSessionID()), est, nil
}

// record is the peer's stored resumption record; ok false without one.
func (r *recordRig) record(t *testing.T) (store.ResumptionRecord, bool) {
	t.Helper()
	rec, err := r.st.GetResumptionByPeer(context.Background(), 1, r.fx.peer.NodeID)
	if errors.Is(err, store.ErrResumptionNotFound) {
		return store.ResumptionRecord{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec, true
}

// established runs a full handshake to its completion and returns the
// record it saved.
func (r *recordRig) established(t *testing.T) store.ResumptionRecord {
	t.Helper()
	id, est := r.full(t)
	if !est.complete(datatype.SessionID(id), true) {
		t.Fatal("the full handshake's session is not established")
	}
	rec, ok := r.record(t)
	if !ok {
		t.Fatal("no record after an established full handshake")
	}
	return rec
}

func TestCASEResponderSavesTheRecordOfAnEstablishedSessionOnly(t *testing.T) {
	t.Parallel()
	t.Run("does not complete a resumption whose session closed during the handshake", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		r1 := r.established(t)
		op, id, est := r.resume(t, r1)
		if mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
			t.Fatalf("resume answered with opcode %#x", op)
		}
		if err := r.sessions.Close(datatype.SessionID(id)); err != nil {
			t.Fatal(err)
		}
		if est.complete(datatype.SessionID(id), true) {
			t.Fatal("a resumed session closed during its handshake was established")
		}
		if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, r1.ResumptionID) {
			t.Fatalf("record %x, %v; want the former record %x kept", got.ResumptionID, ok, r1.ResumptionID)
		}
	})
	t.Run("keeps a new full CASE session whose SigmaFinished went out but was not acknowledged", func(t *testing.T) {
		t.Parallel()
		// The Success's first transmission establishes the session and saves
		// the record; the missing acknowledgement itself is not played here.
		r := newRecordRig(t)
		id, est := r.full(t)
		if !est.complete(datatype.SessionID(id), true) {
			t.Fatal("not established")
		}
		if _, ok := r.record(t); !ok {
			t.Fatal("no record for the established session")
		}
	})
	t.Run("keeps a new full CASE session and saves its record when SigmaFinished fails after it went out for another reason", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		id, est := r.full(t)
		if !est.complete(datatype.SessionID(id), true) {
			t.Fatal("not established")
		}
		if _, err := r.sessions.Get(datatype.SessionID(id)); err != nil {
			t.Fatalf("the established session is gone: %v", err)
		}
		if _, ok := r.record(t); !ok {
			t.Fatal("no record for the established session")
		}
	})
	t.Run("does not complete a new full CASE session that closed before SigmaFinished went out", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		id, est := r.full(t)
		if err := r.sessions.Close(datatype.SessionID(id)); err != nil {
			t.Fatal(err)
		}
		if est.complete(datatype.SessionID(id), true) {
			t.Fatal("a session closed before its Success went out was established")
		}
		if got, ok := r.record(t); ok {
			t.Fatalf("a record %x was saved for a session never established", got.ResumptionID)
		}
	})
}

// TestCASEResumeRecordReplacedOnlyOnceConfirmed: a resume replaces the
// presented record only once the initiator's Success established the
// session; one it does not confirm leaves the record — and its id free for
// the next resume. A record whose store fails keeps its id claimed.
func TestCASEResumeRecordReplacedOnlyOnceConfirmed(t *testing.T) {
	t.Parallel()
	t.Run("a resume the initiator does not confirm keeps the record", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		r1 := r.established(t)
		op, id, est := r.resume(t, r1)
		if mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
			t.Fatalf("resume answered with opcode %#x", op)
		}
		if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, r1.ResumptionID) {
			t.Fatalf("record %x, %v before the Success; want the former %x", got.ResumptionID, ok, r1.ResumptionID)
		}
		if est.complete(datatype.SessionID(id), false) {
			t.Fatal("a failed resume was established")
		}
		if got, ok := r.record(t); !ok || !bytes.Equal(got.ResumptionID, r1.ResumptionID) {
			t.Fatalf("record %x, %v after the failure; want the former %x", got.ResumptionID, ok, r1.ResumptionID)
		}
		if op, _, _ := r.resume(t, r1); mrp.SCOpcode(op) != mrp.SCOpcodeSigma2Resume {
			t.Fatalf("the next resume with the kept record answered %#x; its id is still claimed", op)
		}
	})
	t.Run("a confirmed resume renews the id and keeps the parameters", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		r1 := r.established(t)
		_, id, est := r.resume(t, r1)
		if !est.complete(datatype.SessionID(id), true) {
			t.Fatal("the confirmed resume was not established")
		}
		got, ok := r.record(t)
		if !ok || bytes.Equal(got.ResumptionID, r1.ResumptionID) {
			t.Fatalf("record %x, %v; want a renewed id", got.ResumptionID, ok)
		}
		if got.SessionParameters != r1.SessionParameters {
			t.Fatalf("parameters %+v; want the former record's %+v", got.SessionParameters, r1.SessionParameters)
		}
		if _, err := r.st.GetResumptionByID(context.Background(), r1.ResumptionID); err == nil {
			t.Fatal("the presented id still resolves")
		}
	})
	t.Run("a record that cannot be stored keeps its id claimed", func(t *testing.T) {
		t.Parallel()
		r := newRecordRig(t)
		r1 := r.established(t)
		_, id, est := r.resume(t, r1)
		r.st.fail.Store(true)
		if !est.complete(datatype.SessionID(id), true) {
			t.Fatal("the confirmed resume was not established")
		}
		r.st.fail.Store(false)
		if op, _, _ := r.resume(t, r1); mrp.SCOpcode(op) == mrp.SCOpcodeSigma2Resume {
			t.Fatal("the presented id resumed again after its replacement failed to store")
		}
	})
}

// TestCASEPendingUnitReplacedUnderItsIDReleasesItsClaim: a session
// installed establishing whose id is handed out again before its
// handshake's completion — closed meanwhile, its id re-used — leaves its
// pending unit to the newer one under that id. The replaced unit ends as a
// failed or closed handshake ends ([caseEstablishment.complete]): its
// presented id goes back, its record's secret copy is cleared, nothing is
// saved. The re-used id is constructed directly (no wrap of the id space):
// two zero entries share id 0, the id an Entry holds before it is opened.
func TestCASEPendingUnitReplacedUnderItsIDReleasesItsClaim(t *testing.T) {
	t.Parallel()
	r := newRecordRig(t)
	_, est := r.adapter(t)
	presented := bytes.Repeat([]byte{0x5a}, 16)
	claim := r.fx.ids.claims.claim(presented)
	if claim == nil {
		t.Fatal("the presented id is claimed already")
	}
	secret := bytes.Repeat([]byte{0x33}, 32)
	older := &pendingCASE{
		entry:     &operational.Entry{},
		rec:       store.ResumptionRecord{FabricIndex: 1, PeerNodeID: r.fx.peer.NodeID, ResumptionID: bytes.Repeat([]byte{0x11}, 16), SharedSecret: secret},
		hasRec:    true,
		presented: claim,
	}
	est.put(older)
	est.put(&pendingCASE{entry: &operational.Entry{}})
	if r.fx.ids.claims.claim(presented) == nil {
		t.Fatal("the replaced unit's presented id is still claimed")
	}
	if !bytes.Equal(secret, make([]byte, 32)) {
		t.Fatal("the replaced unit's secret copy was not cleared")
	}
	if _, ok := r.record(t); ok {
		t.Fatal("a record was saved for the replaced unit")
	}
}
