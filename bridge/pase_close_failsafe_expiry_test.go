// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"slices"
	"testing"
	"time"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
)

// failSafeRig is a bridge a host wired without the node facade: the root's
// GeneralCommissioning on a fake clock, a session registry that lists one
// PASE session and the CASE session commands arrive on. Nothing but the
// bridge's own wiring connects the fail-safe to the sessions.
type failSafeRig struct {
	b   *Bridge
	gc  *core.GeneralCommissioning
	fs  *core.FailSafeControl
	clk *clocktest.Fake
	reg *sessionListingRegistry
	// send dispatches an ArmFailSafe on the CASE session and reads its
	// response.
	send func(exchangeID datatype.ExchangeID, expirySeconds uint16)
}

const (
	failSafeRigCASE uint16             = 91
	failSafeRigPASE datatype.SessionID = 77
)

// encodeArmFailSafe is an InvokeRequest of GeneralCommissioning.ArmFailSafe
// with the given expiry and Breadcrumb 1.
func encodeArmFailSafe(t *testing.T, expirySeconds uint16) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	enc.PutBool(tlv.ContextTag(0), false) // SuppressResponse
	enc.PutBool(tlv.ContextTag(1), false) // TimedRequest
	enc.StartArray(tlv.ContextTag(2))
	enc.StartStruct(tlv.AnonymousTag())
	im.ConcreteCommandPath{Endpoint: 0, Cluster: 0x0030, Command: 0x00}.MarshalTLV(enc, tlv.ContextTag(0))
	enc.StartStruct(tlv.ContextTag(1))
	enc.PutUint16(tlv.ContextTag(0), expirySeconds)
	enc.PutUint(tlv.ContextTag(1), 1)
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	_ = enc.EndContainer()
	body, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encodeArmFailSafe: %v", err)
	}
	return body
}

func newFailSafeRig(t *testing.T) *failSafeRig {
	t.Helper()
	r := &failSafeRig{clk: clocktest.New(time.Unix(1000, 0))}
	var nw *memnet.Network
	r.b, nw = newStartedBridgeNet(t)
	r.b.AttachACLLister(endpoint.UnenforcedACL{})
	gc, gcRole := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{
		Version:            versiontest.Profile(),
		LocationCapability: gencommdef.RegulatoryLocationTypeIndoor, FailSafeExpiryLengthSeconds: 600, Clock: r.clk,
	})
	r.gc = gc
	r.fs = gcRole.Control()
	mustAttachRoot(t, r.b, []contract.ClusterServer{gc})
	r.reg = newSessionListingRegistry(
		operational.SessionInfo{SessionID: failSafeRigPASE, FabricIndex: 1, IsPASE: true},
		operational.SessionInfo{SessionID: datatype.SessionID(failSafeRigCASE), FabricIndex: 1},
	)
	r.b.AttachSessionRegistry(r.reg)
	peerConn, peerSess, peerAddr := chunkTestPeer(t, r.b, nw, datatype.SessionID(failSafeRigCASE))
	r.b.mu.RLock()
	inner := r.b.sessions
	r.b.mu.RUnlock()
	r.b.AttachSessionLookup(caseOnFabricLookup{SessionLookup: inner, id: failSafeRigCASE, fabric: 1})
	r.send = func(exchangeID datatype.ExchangeID, expirySeconds uint16) {
		t.Helper()
		request := encryptIMFromPeer(t, peerSess, datatype.SessionID(failSafeRigCASE), message.ProtocolHeader{
			Opcode: im.OpcodeInvokeRequest, ExchangeID: exchangeID, Initiator: true, NeedsAck: true,
		}, encodeArmFailSafe(t, expirySeconds))
		if err := r.b.dispatch(context.Background(), request, peerAddr); err != nil {
			t.Fatalf("dispatch of ArmFailSafe(%d): %v", expirySeconds, err)
		}
		reply, _, ok := readOneIMDatagram(t, peerConn, peerSess, 5*time.Second)
		if !ok || reply.Opcode != im.OpcodeInvokeResponse {
			t.Fatalf("ArmFailSafe(%d): reply = (%v, opcode %#x), want the InvokeResponse", expirySeconds, ok, reply.Opcode)
		}
	}
	return r
}

// waitClosed waits until the registry closed a session and returns the
// distinct ids it closed.
func (r *failSafeRig) waitClosed(t *testing.T) []datatype.SessionID {
	t.Helper()
	r.reg.awaitClose(t)
	ids := r.reg.closedIDs()
	slices.Sort(ids)
	return slices.Compact(ids)
}

// TestFailSafeExpiryThroughTheBridgeClosesThePASESessions: the bridge
// clears the PASE sessions when the fail-safe of the root's
// GeneralCommissioning expires without a CommissioningComplete, for a host
// that wired nothing for it — no node facade, no fail-safe-expiry hook.
// Mirrors matter.js
// packages/protocol/src/common/FailsafeContext.ts:281-283 at 2fc8945be
// (rollback, step 2 of the cleanup in Core §11.10.7.2, numbered 1 there: an
// open PASE session ends → closePaseSession, :191-196). A host that had to
// make the close from its own hook, and did not, would keep the
// commissioning channel's implicit Administer open.
func TestFailSafeExpiryThroughTheBridgeClosesThePASESessions(t *testing.T) {
	t.Parallel()
	t.Run("the timer", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newFailSafeRig(t)
			r.send(0x3001, 10)
			if !r.gc.FailSafeArmed() {
				t.Fatal("ArmFailSafe(10) did not arm the fail-safe: the test checks nothing")
			}
			// An armed fail-safe closes nothing: the commissioning it covers
			// is still running.
			r.clk.Advance(5 * time.Second)
			r.clk.Yield() // whatever the five seconds made runnable has run
			if got := r.reg.closedIDs(); len(got) != 0 {
				t.Fatalf("sessions closed while the fail-safe is armed = %v, want none", got)
			}
			r.clk.Advance(6 * time.Second)
			if got := r.waitClosed(t); !slices.Equal(got, []datatype.SessionID{failSafeRigPASE}) {
				t.Fatalf("sessions closed after the fail-safe's timer = %v, want the PASE session [%d] alone", got, failSafeRigPASE)
			}
		})
	})
	t.Run("ArmFailSafe with expiry 0", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newFailSafeRig(t)
			r.send(0x3002, 60)
			r.send(0x3003, 0)
			if r.gc.FailSafeArmed() {
				t.Fatal("ArmFailSafe(0) did not disarm the fail-safe: the test checks nothing")
			}
			if got := r.waitClosed(t); !slices.Equal(got, []datatype.SessionID{failSafeRigPASE}) {
				t.Fatalf("sessions closed after ArmFailSafe(0) = %v, want the PASE session [%d] alone", got, failSafeRigPASE)
			}
		})
	})
	t.Run("ExpireFailSafe", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			r := newFailSafeRig(t)
			r.send(0x3004, 60)
			r.fs.ExpireFailSafe(context.Background())
			if got := r.waitClosed(t); !slices.Equal(got, []datatype.SessionID{failSafeRigPASE}) {
				t.Fatalf("sessions closed after ExpireFailSafe = %v, want the PASE session [%d] alone", got, failSafeRigPASE)
			}
		})
	})
}

// TestFailSafeExpiredAfterItsInteractionClosesAtOnce holds the bridge's
// session closer on its own: called with the context of an interaction
// whose response is out — what a fail-safe's timer hands its hooks, the
// context of the ArmFailSafe that armed it — closes the sessions at once.
// A close registered with that interaction's spent after-response list
// would never run.
func TestFailSafeExpiredAfterItsInteractionClosesAtOnce(t *testing.T) {
	t.Parallel()
	b, mgr, _ := paseCloseBridge(t)
	after := &im.AfterResponse{}
	ctx := im.WithAfterResponse(context.Background(), after)
	after.Run() // the interaction's response is out
	b.failSafeSessionsClosed(ctx)
	if got := openPASESessions(mgr); got != 0 {
		t.Errorf("PASE sessions after the fail-safe expired = %d, want 0", got)
	}
	// A second call finds nothing and does nothing.
	b.failSafeSessionsClosed(ctx)
	b.failSafeSessionsClosed(context.Background())
	if got := openPASESessions(mgr); got != 0 {
		t.Errorf("PASE sessions after a repeated call = %d, want 0", got)
	}
}

// TestRevokeWindowThroughTheBridgeClosesThePASESessions: a window attached
// to the bridge closes the PASE sessions when it is revoked, for a host
// that wired no PaseSessionCloser. Mirrors matter.js
// packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:143-147
// at 2fc8945be (revokeCommissioning: getPaseSession().initiateClose()).
func TestRevokeWindowThroughTheBridgeClosesThePASESessions(t *testing.T) {
	t.Parallel()
	t.Run("no closer wired", func(t *testing.T) {
		t.Parallel()
		b, mgr, _ := paseCloseBridge(t)
		w := NewDisarmedWindowForTest()
		b.AttachCommissioningWindow(w)
		if err := w.RevokeWindow(context.Background()); err != nil {
			t.Fatalf("RevokeWindow: %v", err)
		}
		if got := openPASESessions(mgr); got != 0 {
			t.Errorf("PASE sessions after RevokeWindow = %d, want 0", got)
		}
	})
	t.Run("revoked over the PASE session itself", func(t *testing.T) {
		t.Parallel()
		// The close waits for the command's response
		// (connectedhomeip's TC-CADMIN-1.10 step 9).
		b, mgr, _ := paseCloseBridge(t)
		w := NewDisarmedWindowForTest()
		b.AttachCommissioningWindow(w)
		after := &im.AfterResponse{}
		ctx := im.WithAfterResponse(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), after)
		if err := w.RevokeWindow(ctx); err != nil {
			t.Fatalf("RevokeWindow: %v", err)
		}
		if got := openPASESessions(mgr); got != 1 {
			t.Fatalf("PASE sessions before the response = %d, want 1", got)
		}
		after.Run()
		if got := openPASESessions(mgr); got != 0 {
			t.Errorf("PASE sessions after the response = %d, want 0", got)
		}
	})
	t.Run("the host's closer still runs", func(t *testing.T) {
		t.Parallel()
		b, mgr, _ := paseCloseBridge(t)
		w := NewDisarmedWindowForTest()
		host := &countingPaseCloser{}
		w.SetPaseSessionCloser(host)
		b.AttachCommissioningWindow(w)
		if err := w.RevokeWindow(context.Background()); err != nil {
			t.Fatalf("RevokeWindow: %v", err)
		}
		if host.calls != 1 {
			t.Errorf("the host's PaseSessionCloser ran %d times, want 1", host.calls)
		}
		if got := openPASESessions(mgr); got != 0 {
			t.Errorf("PASE sessions after RevokeWindow = %d, want 0 — the host's closer closed none, the bridge's must", got)
		}
	})
	t.Run("a window that was never attached", func(t *testing.T) {
		t.Parallel()
		// Without a bridge there are no sessions to own: the revoke
		// succeeds and closes none.
		w := NewDisarmedWindowForTest()
		if err := w.RevokeWindow(context.Background()); err != nil {
			t.Fatalf("RevokeWindow: %v", err)
		}
	})
}

// countingPaseCloser is a host's PaseSessionCloser that closes nothing.
type countingPaseCloser struct{ calls int }

func (c *countingPaseCloser) ClosePaseSessions(context.Context, uint64) ([]datatype.SessionID, error) {
	c.calls++
	return nil, nil
}
