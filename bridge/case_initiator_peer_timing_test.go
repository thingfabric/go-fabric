// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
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
// peer's timing: the base interval its Sigma1 was tracked on, and the
// MRP schedule of the session it opened.
type initiatedTiming struct {
	sigma1Base              time.Duration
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
		responder := sigma.NewResponder(peerID, caseTestVerifier{}, 0x2001)
		responder.SetIdentityResolver(oneFabricResolver{ours: peerID, rootPub: rootPub})
		adapter := NewCaseAdapter(responder)
		responder.SetSessionParameters(responderParams) // after the adapter's default
		sessions := operational.NewManager(nil)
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
					e, oerr := sessions.OpenFromSigmaAsInitiator(stake, 1, 0xBBBB, res.PeerNodeID, res.PeerSessionID, res.PeerCATs, res.Keys, res.PeerSessionParams, known)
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
		if err := r.b.dispatch(ctx, responderDatagram(77, datatype.NodeID(s1Hdr.SourceNodeID), sigma2, s2), r.peer.LocalAddr()); err != nil {
			t.Fatalf("dispatch(Sigma2): %v", err)
		}
		s3Hdr, s3Proto, s3 := readPayloadAR630(t, r, "the Sigma3 this node sends")
		if mrp.SCOpcode(s3Proto.Opcode) != mrp.SCOpcodeSigma3 {
			t.Fatalf("the peer got opcode %#x, want Sigma3", s3Proto.Opcode)
		}
		if base := trackedBase(t, r, s1Proto.ExchangeID); base != got.sigma1Base {
			t.Errorf("Sigma3 tracked on %v, Sigma1 on %v: want the handshake's one timing", base, got.sigma1Base)
		}
		op, ok, err := replyParts(adapter.ProcessSigma3(s3))
		if err != nil || op != mrp.SCOpcodeStatusReport {
			t.Fatalf("the responder answered Sigma3 with opcode %#x, err %v", op, err)
		}
		report := message.ProtocolHeader{
			Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: s1Proto.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
			NeedsAck: true, HasAck: true, AckCounter: s3Hdr.MessageCounter,
		}
		if err := r.b.dispatch(ctx, responderDatagram(78, datatype.NodeID(s1Hdr.SourceNodeID), report, ok), r.peer.LocalAddr()); err != nil {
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
		got.idle, got.active, got.threshold, _ = entry.PeerMRPSchedule()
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
	for key, e := range tr.pending {
		if key.sessionID == 0 && e.exchangeID == exchangeID {
			return tr.entryBase(0, e.peer, time.Now())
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
// fallback, peer/Peer.ts:300-302) and counts the peer idle
// (session/UnsecuredSession.ts:36); MRP paces on it (protocol/MRP.ts:172-181).
func TestCASEInitiatorPacesSigma1OnThePeersComposedTiming(t *testing.T) {
	t.Parallel()
	txt := sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second}
	for _, c := range []struct {
		name   string
		record *sessionparams.Parameters
		txt    sessionparams.Intervals
		want   time.Duration
	}{
		{"record beats TXT", &sessionparams.Parameters{SessionIdleInterval: 7000}, txt, 7 * time.Second},
		{"TXT where the record states none", &sessionparams.Parameters{SessionActiveInterval: 900}, txt, 5 * time.Second},
		{"TXT without a record", nil, txt, 5 * time.Second},
		{"default with neither", nil, sessionparams.Intervals{}, mrp.SessionIdleIntervalDefault},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := runInitiatedTiming(t, c.record, c.txt, nil).sigma1Base; got != c.want {
				t.Errorf("Sigma1 base interval %v, want %v", got, c.want)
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
// fills a field it leaves out. Mirrors matter.js CaseClient.ts:246-248
// (`timingParameters = responderSessionParams`), Session.ts:261-266 and
// SessionIntervals.ts:36-42.
func TestCASEInitiatorSessionResetsOnAPartialSigma2Struct(t *testing.T) {
	t.Parallel()
	got := runInitiatedTiming(t,
		&sessionparams.Parameters{SessionIdleInterval: 7000},
		sessionparams.Intervals{Idle: 5 * time.Second, Active: time.Second, ActiveThreshold: 2 * time.Second},
		&sessionparams.Parameters{SessionActiveInterval: 700})
	if got.idle != mrp.SessionIdleIntervalDefault || got.active != 700*time.Millisecond || got.threshold != mrp.SessionActiveThresholdDefault {
		t.Errorf("session schedule idle %v active %v threshold %v, want %v 700ms %v",
			got.idle, got.active, got.threshold, mrp.SessionIdleIntervalDefault, mrp.SessionActiveThresholdDefault)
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
}
