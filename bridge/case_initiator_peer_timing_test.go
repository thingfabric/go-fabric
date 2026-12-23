// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// initiatedTiming is what one full CASE this node opened showed of the
// peer's timing: the base intervals its Sigma1 and its Sigma3 were tracked
// on, and the MRP schedule of the session it opened.
type initiatedTiming struct {
	sigma1Base, sigma3Base  time.Duration
	idle, active, threshold time.Duration
}

// runInitiatedTiming runs a full CASE this node opens through
// [Bridge.initiateCASE]: the provider hands record as the peer's known
// parameters, the resolver answers txt as the TXT record's intervals, and
// the responder's Sigma2 states responderParams (nil: no SessionParameters
// struct). The session is opened on an operational.Manager with the known
// parameters OnEstablished receives, as node's provider does.
func runInitiatedTiming(t *testing.T, record *sessionparams.Parameters, txt sessionparams.Intervals, responderParams *sessionparams.Parameters) initiatedTiming {
	t.Helper()
	var got initiatedTiming
	inBubble(t, func(t *testing.T) {
		r := newUnsecuredRig(t)
		root, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rootPub := elliptic.Marshal(elliptic.P256(), root.X, root.Y) //nolint:staticcheck // the tests' encoding of the root key
		ipk := newCaseTestIPK(t)
		peerID := newCaseTestIdentity(t, 0xAAAA, 1, ipk)
		responder := sigma.ResponderConfig{
			Identity: peerID, Verifier: caseTestVerifier{}, SessionID: 0x2001,
			Resolver:          oneFabricResolver{ours: peerID, rootPub: rootPub},
			SessionParameters: cmp.Or(responderParams, &sessionparams.Parameters{}), // empty: it states none
		}
		adapter := NewCaseAdapter(CaseConfig{Responder: responder})
		sessions := operational.NewManager()
		var entry *operational.Entry
		provider := func(context.Context, datatype.FabricIndex, datatype.NodeID) (*CaseInitiation, error) {
			stake, err := sessions.AllocateStake()
			if err != nil {
				return nil, err
			}
			initiator, err := sigma.NewPeerInitiator(sigma.InitiatorConfig{
				Identity: newCaseTestIdentity(t, 0xBBBB, 1, ipk), Verifier: caseTestVerifier{},
				SessionID: stake.ID, PeerNodeID: 0xAAAA, RootPublicKey: rootPub,
			})
			if err != nil {
				return nil, err
			}
			return &CaseInitiation{
				Initiator:           initiator,
				KnownPeerParameters: record,
				OnEstablished: func(_ context.Context, res sigma.InitiatorResult, known *sessionparams.Parameters) error {
					e, oerr := sessions.OpenFromSigmaAsInitiator(stake, operational.CASESession{FabricIndex: 1, LocalNodeID: 0xBBBB, PeerNodeID: res.PeerNodeID, PeerSessionID: res.PeerSessionID, PeerCATs: res.PeerCATs, Keys: res.Keys, PeerParameters: res.PeerSessionParams, KnownParameters: known})
					entry = e
					return oerr
				},
				OnAbandoned: func() { sessions.ReleaseStake(stake) },
			}, nil
		}
		peerAddr, _ := r.peer.LocalAddr().(*net.UDPAddr)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := r.b.initiateCASE(ctx, provider, staticResolver{addr: peerAddr, intervals: txt}, 1, 0xAAAA)
			done <- err
		}()
		s1Hdr, s1Proto, s1 := readPayloadAR630(t, r, "the Sigma1 this node sends")
		if mrp.SCOpcode(s1Proto.Opcode) != mrp.SCOpcodeSigma1 {
			t.Fatalf("the peer got opcode %#x, want Sigma1", s1Proto.Opcode)
		}
		got.sigma1Base = trackedBase(t, r, s1Proto.ExchangeID)
		op, s2, err := replyParts(adapter.ProcessSigma1(s1))
		if err != nil || op != mrp.SCOpcodeSigma2 {
			t.Fatalf("the responder answered opcode %#x, err %v; want a Sigma2", op, err)
		}
		sigma2 := message.ProtocolHeader{
			Opcode: uint8(mrp.SCOpcodeSigma2), ExchangeID: s1Proto.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
			NeedsAck: true, HasAck: true, AckCounter: s1Hdr.MessageCounter,
		}
		if err := r.b.dispatch(ctx, responderDatagram(77, datatype.NodeID(s1Hdr.SourceNodeID), sigma2, s2), routeOf(r.peer.LocalAddr())); err != nil {
			t.Fatalf("dispatch(Sigma2): %v", err)
		}
		s3Hdr, s3Proto, s3 := readPayloadAR630(t, r, "the Sigma3 this node sends")
		if mrp.SCOpcode(s3Proto.Opcode) != mrp.SCOpcodeSigma3 {
			t.Fatalf("the peer got opcode %#x, want Sigma3", s3Proto.Opcode)
		}
		got.sigma3Base = trackedBase(t, r, s1Proto.ExchangeID)
		op, ok, err := replyParts(adapter.ProcessSigma3(s3))
		if err != nil || op != mrp.SCOpcodeStatusReport {
			t.Fatalf("the responder answered Sigma3 with opcode %#x, err %v", op, err)
		}
		report := message.ProtocolHeader{
			Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: s1Proto.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
			NeedsAck: true, HasAck: true, AckCounter: s3Hdr.MessageCounter,
		}
		if err := r.b.dispatch(ctx, responderDatagram(78, datatype.NodeID(s1Hdr.SourceNodeID), report, ok), routeOf(r.peer.LocalAddr())); err != nil {
			t.Fatalf("dispatch(StatusReport): %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("initiateCASE: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("the handshake did not end")
		}
		s := entry.PeerMRPSchedule()
		got.idle, got.active, got.threshold = s.Idle, s.Active, s.Threshold
	})
	return got
}

// trackedBase is the base interval the tracked message of the handshake's
// exchange is retransmitted on now.
func trackedBase(t *testing.T, r *unsecuredRig, exchangeID datatype.ExchangeID) time.Duration {
	t.Helper()
	tr := r.b.outboundReliable
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for _, e := range tr.entriesLocked() {
		if e.exchange.SessionID == 0 && e.exchange.ExchangeID == exchangeID {
			if e.peer == nil {
				return mrp.SessionIdleIntervalDefault
			}
			return e.peer.base(time.Now())
		}
	}
	t.Fatalf("no message of exchange %#x tracked", exchangeID)
	return 0
}

// TestCASEInitiatorPacesSigma1OnThePeersComposedTiming: the Sigma1 of a
// CASE this node opens is retransmitted on the peer's idle interval as the
// node knows it — per field the record's, else the TXT record's, else the
// spec default — with the peer assumed idle. Mirrors matter.js: the
// initiator's unsecured session takes Peer.sessionParameters
// (packages/protocol/src/peer/PeerConnection.ts:582-586; reported → SII →
// fallback, peer/Peer.ts:303-305) and counts the peer idle
// (session/UnsecuredSession.ts:36); MRP paces on it (protocol/MRP.ts:172-181).
// The intervals are clamped to sessionparams.MaxUnauthenticatedInterval for
// the handshake. The Sigma3 goes at the composed active interval when the
// peer's Sigma2 states no intervals: matter.js marks the peer active on
// every decoded message (protocol/ExchangeManager.ts:302-363,
// session/Session.ts:142-148, :150-152, MRP.ts:181).
func TestCASEInitiatorPacesSigma1OnThePeersComposedTiming(t *testing.T) {
	t.Parallel()
	txt := sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second}
	for _, c := range []struct {
		name         string
		record       *sessionparams.Parameters
		txt          sessionparams.Intervals
		want, sigma3 time.Duration
		sigma2       *sessionparams.Parameters
	}{
		{"record beats TXT", &sessionparams.Parameters{SessionIdleInterval: 7000}, txt, 7 * time.Second, time.Second, nil},
		{"TXT where the record states none", &sessionparams.Parameters{SessionActiveInterval: 900}, txt, 5 * time.Second, 900 * time.Millisecond, nil},
		{"TXT without a record", nil, txt, 5 * time.Second, time.Second, nil},
		{"default with neither", nil, sessionparams.Intervals{}, mrp.SessionIdleIntervalDefault, mrp.SessionActiveIntervalDefault, nil},
		{"clamped for the handshake", &sessionparams.Parameters{SessionIdleInterval: 36_000_000}, sessionparams.Intervals{}, time.Hour, mrp.SessionActiveIntervalDefault, nil},
		{"Sigma3 on Sigma2's stated active interval", nil, txt, 5 * time.Second, 450 * time.Millisecond, &sessionparams.Parameters{SessionActiveInterval: 450}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := runInitiatedTiming(t, c.record, c.txt, c.sigma2)
			if got.sigma1Base != c.want {
				t.Errorf("Sigma1 base interval %v, want %v", got.sigma1Base, c.want)
			}
			if got.sigma3Base != c.sigma3 {
				t.Errorf("Sigma3 base interval %v, want the active %v", got.sigma3Base, c.sigma3)
			}
		})
	}
}

// TestCASEInitiatorSessionTakesComposedTimingWithoutSigma2Parameters: a
// full CASE whose Sigma2 states no SessionParameters opens a session on
// the composed timing — the record's interval, the TXT record's where the
// record states none — as matter.js's session inherits the unsecured
// session's parameters (packages/protocol/src/session/case/CaseClient.ts:252-255).
func TestCASEInitiatorSessionTakesComposedTimingWithoutSigma2Parameters(t *testing.T) {
	t.Parallel()
	got := runInitiatedTiming(t,
		&sessionparams.Parameters{SessionIdleInterval: 7000},
		sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second},
		nil)
	if got.idle != 7*time.Second || got.active != time.Second || got.threshold != 2*time.Second {
		t.Errorf("session schedule idle %v active %v threshold %v, want 7s 1s 2s", got.idle, got.active, got.threshold)
	}
}

// TestCASEInitiatorSessionResetsOnAPartialSigma2Struct: a Sigma2 that
// states a SessionParameters struct replaces all three intervals, each the
// stated value or the spec default — neither the record nor the TXT record
// fills a field it leaves out — already for the Sigma3, which goes at
// Sigma2's stated-or-default active interval. Mirrors matter.js
// CaseClient.ts:246-248 (`timingParameters = responderSessionParams`,
// before sendSigma3 :335), Session.ts:261-266 and SessionIntervals.ts:36-42.
func TestCASEInitiatorSessionResetsOnAPartialSigma2Struct(t *testing.T) {
	t.Parallel()
	got := runInitiatedTiming(t,
		&sessionparams.Parameters{SessionIdleInterval: 7000, SessionActiveInterval: 900},
		sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second},
		&sessionparams.Parameters{SessionIdleInterval: 1200})
	if got.sigma3Base != mrp.SessionActiveIntervalDefault {
		t.Errorf("Sigma3 base interval %v, want Sigma2's default active %v", got.sigma3Base, mrp.SessionActiveIntervalDefault)
	}
	if got.idle != 1200*time.Millisecond || got.active != mrp.SessionActiveIntervalDefault || got.threshold != mrp.SessionActiveThresholdDefault {
		t.Errorf("session schedule idle %v active %v threshold %v, want 1.2s %v %v",
			got.idle, got.active, got.threshold, mrp.SessionActiveIntervalDefault, mrp.SessionActiveThresholdDefault)
	}
}

// TestKnownAfterHandshake: the session's fallback is the record on a
// resumption, the composed timing after a Sigma2 without SessionParameters
// and nothing after one with them.
func TestKnownAfterHandshake(t *testing.T) {
	t.Parallel()
	record := &sessionparams.Parameters{SessionIdleInterval: 7000}
	composed := composePeerTiming(record, sessionparams.Intervals{Active: time.Second})
	if got := knownAfterHandshake(sigma.InitiatorResult{Resumed: true}, record, composed); got != record {
		t.Errorf("resumption: known %v, want the record", got)
	}
	if got := knownAfterHandshake(sigma.InitiatorResult{PeerSessionParams: &sessionparams.Parameters{}}, record, composed); got != nil {
		t.Errorf("Sigma2 with SessionParameters: known %v, want nil", got)
	}
	if got := knownAfterHandshake(sigma.InitiatorResult{}, record, composed); got == nil || *got != composed {
		t.Errorf("Sigma2 without SessionParameters: known %v, want %+v", got, composed)
	}
	if composed.SessionIdleInterval != 7000 || composed.SessionActiveInterval != 1000 || composed.SessionActiveThreshold != 0 {
		t.Errorf("composed %+v, want idle 7000 (record), active 1000 (TXT), threshold 0 (default)", composed)
	}
	// The record wins per field over a TXT record that states all three.
	perField := composePeerTiming(&sessionparams.Parameters{SessionActiveInterval: 900, SessionActiveThreshold: 3000},
		sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second})
	if perField.SessionIdleInterval != 5000 || perField.SessionActiveInterval != 900 || perField.SessionActiveThreshold != 3000 {
		t.Errorf("composed %+v, want idle 5000 (TXT), active 900 and threshold 3000 (record)", perField)
	}
}
