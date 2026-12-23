// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// nodeAddr is the node of the responder rig as the controller's peer.
var nodeAddr = exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID}

// isSuccess reports a datagram that is the responder's Success
// StatusReport on the unsecured session.
func isSuccess(d []byte) bool {
	opcode, payload, ok := unsecuredMessage(d)
	if !ok || opcode != mrp.SCOpcodeStatusReport {
		return false
	}
	r, ok := mrp.DecodeStatusReport(payload)
	return ok && r.General == mrp.GeneralStatusSuccess && mrp.SecureChannelStatusCode(r.Protocol) == mrp.SecureChannelStatusSuccess
}

// TestCASEServerResponderSessionEstablishing: the CASE responder's session
// is registered establishing and established when its Success first went
// out (full handshake) or the initiator's Success arrived (resumption) —
// matter.js CaseServer.ts:186-220, :317-367 at effbe2151.
func TestCASEServerResponderSessionEstablishing(t *testing.T) {
	t.Parallel()
	t.Run("is listed but not handed over while the Success goes out", func(t *testing.T) {
		t.Parallel()
		// SessionsFor (routing, peer loss, close) sees the session while
		// it establishes; OnSession, which feeds the peer set — the
		// established view — runs only after the establishment
		// (SessionManager.ts:702-705, PeerSet.ts:104-110 at effbe2151).
		r := newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		type look struct{ listed, handedOver bool }
		looks := make(chan look, 8)
		r.serverRec.setHook(func(d []byte) {
			if isSuccess(d) {
				looks <- look{listed: len(r.serverMgr.SessionsFor(nodeAddr)) == 1, handedOver: len(r.sessions) > 0}
			}
		})
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE: %v", err)
		}
		server := r.accepted(t)
		l := <-looks
		if !l.listed || l.handedOver {
			t.Fatalf("at the Success: listed %v, handed over %v; want listed and not handed over", l.listed, l.handedOver)
		}
		if got := r.serverMgr.SessionsFor(nodeAddr); len(got) != 1 || got[0] != server {
			t.Fatalf("SessionsFor = %v", got)
		}
	})
	t.Run("hands the session over at the Success's first transmission, before its acknowledgement", func(t *testing.T) {
		t.Parallel()
		// The session joins the established view — where the peer set
		// adopts it — on its established event, at the Success's first
		// transmission (CaseServer.ts:341, SessionManager.ts:1274-1280,
		// PeerSet.ts:104-110 at effbe2151; findings F-b25ed960-35). The
		// node's acknowledgements are lost, so the responder retransmits
		// its Success: at the retransmission the session is handed over,
		// while the send still waits for the acknowledgement.
		r := newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		r.nodeRec.setRefuse(func(d []byte) error {
			if opcode, _, ok := unsecuredMessage(d); ok && opcode == mrp.StandaloneAckOpcode {
				return errors.New("test: the Success's acknowledgement is lost")
			}
			return nil
		})
		var successes atomic.Int32
		retransmitted := make(chan bool, 1)
		r.serverRec.setHook(func(d []byte) {
			if isSuccess(d) && successes.Add(1) == 2 {
				retransmitted <- len(r.sessions) > 0
			}
		})
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE: %v", err)
		}
		select {
		case handedOver := <-retransmitted:
			if !handedOver {
				t.Fatal("the Success was retransmitted before the session was handed over")
			}
		case <-ctx.Done():
			t.Fatal("the Success was not retransmitted")
		}
		r.server.Close()
	})
	t.Run("keeps the session and saves its record when the send of the Success fails after it went out", func(t *testing.T) {
		t.Parallel()
		// The initiator may be using the session already when the
		// acknowledgement of our Success stays out: it is not closed for that
		// (packages/protocol/src/session/case/CaseServer.ts:342-353 at
		// effbe2151; decision 288).
		// The send
		// fails in its ack wait: the node's acknowledgements are lost and
		// the responder is closed, which ends the wait.
		r := newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		r.nodeRec.setRefuse(func(d []byte) error {
			if opcode, _, ok := unsecuredMessage(d); ok && opcode == mrp.StandaloneAckOpcode {
				return errors.New("test: the Success's acknowledgement is lost")
			}
			return nil
		})
		wentOut := make(chan struct{}, 8)
		r.serverRec.setHook(func(d []byte) {
			if isSuccess(d) {
				wentOut <- struct{}{}
			}
		})
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE: %v", err)
		}
		<-wentOut
		r.server.Close()
		var server *exchange.Session
		select {
		case server = <-r.sessions:
		default:
			t.Fatal("the session whose Success went out was not handed over")
		}
		if server.IsClosing() {
			t.Fatal("the session closed")
		}
		if _, ok, _ := r.store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID}); !ok {
			t.Fatal("no resumption record saved")
		}
	})
	t.Run("closes the session when the first transmission of the Success fails", func(t *testing.T) {
		t.Parallel()
		r := newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		refused := make(chan struct{}, 8)
		r.serverRec.setRefuse(func(d []byte) error {
			if isSuccess(d) {
				refused <- struct{}{}
				return errors.New("test: the Success is not sent")
			}
			return nil
		})
		opened := make(chan struct{})
		go func() {
			defer close(opened)
			_, _, _ = r.open(ctx, r.nodeFabric)
		}()
		defer func() { cancel(); <-opened }()
		select {
		case <-refused:
		case <-ctx.Done():
			t.Fatal("no Success attempted")
		}
		// Close waits for the handshake in flight, which ended at the
		// refused Success.
		r.server.Close()
		if got := r.serverMgr.SessionsFor(nodeAddr); len(got) != 0 {
			t.Fatalf("the session whose Success never went out is still registered: %v", got)
		}
		if len(r.sessions) != 0 {
			t.Fatal("the session was handed over")
		}
		if _, ok, _ := r.store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID}); ok {
			t.Fatal("a resumption record was saved")
		}
	})
	t.Run("refuses a resumed session its fabric's teardown closed while it established", func(t *testing.T) {
		t.Parallel()
		// The fabric's sessions are closed between Sigma2_Resume and the
		// initiator's Success: the session is never established, not
		// handed over, its record not moved, and the handshake answered
		// with InvalidParam — CaseServer.ts:213-220, :377-386, :84-96 at
		// effbe2151 with Fabric.ts:493-497.
		r := newResponderRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if _, _, err := r.open(ctx, r.nodeFabric); err != nil {
			t.Fatalf("CASE: %v", err)
		}
		first := r.accepted(t)
		// The session is handed over at its Success's first transmission,
		// before the responder saves its record (CaseServer.ts:341, :367 at
		// effbe2151): the record's id is read off the initiator's, which it
		// saved on that Success, before its CASE returned.
		before, ok, _ := r.nodeStore.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 3, NodeID: controllerNodeID})
		if !ok {
			t.Fatal("the initiator saved no resumption record")
		}
		reported := make(chan struct{}, 8)
		r.serverRec.setHook(func(d []byte) {
			opcode, payload, ok := unsecuredMessage(d)
			if !ok {
				return
			}
			switch opcode {
			case mrp.SCOpcodeSigma2Resume:
				for _, s := range r.serverMgr.SessionsFor(nodeAddr) {
					s.Close()
				}
			case mrp.SCOpcodeStatusReport:
				if sr, ok := mrp.DecodeStatusReport(payload); ok && sr.General == mrp.GeneralStatusFailure {
					reported <- struct{}{}
				}
			default:
			}
		})
		if _, resumed, err := r.open(ctx, r.nodeFabric); err != nil || !resumed {
			t.Fatalf("resumed CASE: resumed %v, %v", resumed, err)
		}
		select {
		case <-reported:
		case <-ctx.Done():
			t.Fatalf("no failure reported; reports %+v", r.serverRec.unsecuredStatusReports())
		}
		if n := statusCount(r.serverRec.unsecuredStatusReports(), mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam); n != 1 {
			t.Fatalf("%d InvalidParam reports; reports %+v", n, r.serverRec.unsecuredStatusReports())
		}
		if len(r.sessions) != 0 {
			t.Fatal("the session closed during its establishment was handed over")
		}
		if !first.IsClosed() || slices.ContainsFunc(r.serverMgr.SessionsFor(nodeAddr), func(s *exchange.Session) bool { return !s.IsClosing() }) {
			t.Fatal("a session of the torn-down fabric is still open")
		}
		after, _, _ := r.store.FindResumptionRecord(context.Background(), exchange.PeerAddress{FabricIndex: 1, NodeID: testNodeID})
		if !bytes.Equal(after.ResumptionID, before.ResumptionID) {
			t.Fatal("the refused resumption moved the record")
		}
	})
}
