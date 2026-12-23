// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// paramsCaseHandler is a CASE handler that kept the initiator's Sigma1
// SessionParameters, as [CaseAdapter.PeerSessionParams] does.
type paramsCaseHandler struct{ params *sessionparams.Parameters }

func (h paramsCaseHandler) PeerSessionParams() *sessionparams.Parameters { return h.params }

// firstWaitRange is the window the first retransmission of a message with
// base interval base falls into: base × MARGIN × (1 + [0, JITTER]).
func firstWaitRange(base time.Duration) (lo, hi time.Duration) {
	lo = time.Duration(float64(base) * mrp.MRPBackoffMargin)
	hi = time.Duration(float64(lo) * (1 + mrp.MRPBackoffJitterFactor))
	return lo, hi
}

// The responder's Sigma2 retransmits at the initiator's stated active
// interval: matter.js creates the responder's unsecured session with the
// peer active (UnsecuredSession.ts:36 `setActiveTimestamp:
// !isInitiator`), and paces Sigma2 by the initiatorSessionParams of a Sigma1
// it accepted — a resumption it can prove, or a fabric it is on
// (packages/protocol/src/session/case/CaseServer.ts:145-155,
// #adoptPeerTimingParameters, called at CaseServer.ts:181 and
// CaseServer.ts:247) —, as the bridge does in
// processSigma1 (bridge/handlers.go), and retransmissionIntervalOf picks
// activeInterval for an active peer (MRP.ts:181, all at effbe2151). An initiator that
// states none still counts active, so the spec default active interval
// (300 ms) applies, not the idle one.
func TestSigma2FirstRetransmitFollowsTheInitiatorsActiveInterval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		handler any
		base    time.Duration
	}{
		"stated": {
			handler: paramsCaseHandler{&sessionparams.Parameters{SessionIdleInterval: 5000, SessionActiveInterval: 100}},
			base:    100 * time.Millisecond,
		},
		"none stated":   {handler: paramsCaseHandler{}, base: mrp.SessionActiveIntervalDefault},
		"no capability": {handler: struct{}{}, base: mrp.SessionActiveIntervalDefault},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
				peer := memPeer(t, nw)
				hdr := &message.Header{MessageCounter: 11, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
				proto := message.ProtocolHeader{
					Initiator:  true,
					NeedsAck:   true,
					Opcode:     uint8(mrp.SCOpcodeSigma1),
					ExchangeID: 0x4242,
					ProtocolID: mrp.SecureChannelProtocolID,
				}
				process := func([]byte) (mrp.HandshakeReply, error) {
					return mrp.HandshakeReply{Opcode: mrp.SCOpcodeSigma2, Payload: []byte{0x15, 0x18}}, nil
				}
				before := time.Now()
				if err := b.handleCase(routeOf(peer.LocalAddr()), hdr, proto, nil, caseAwaitSigma1, stepOf(process, tc.handler)); err != nil {
					t.Fatalf("handleCase: %v", err)
				}
				after := time.Now()
				b.outboundReliable.mu.Lock()
				var entry *outboundEntry
				for _, p := range b.outboundReliable.entriesLocked() {
					if p.exchange.SessionID == 0 && p.exchange.ExchangeID == proto.ExchangeID {
						entry = p
					}
				}
				b.outboundReliable.mu.Unlock()
				if entry == nil {
					t.Fatal("Sigma2 not tracked for retransmission")
				}
				lo, hi := firstWaitRange(tc.base)
				if w := entry.nextSendAt.Sub(before); w < lo {
					t.Fatalf("first retransmit after at most %v, want at least %v", w, lo)
				}
				if w := entry.nextSendAt.Sub(after); w > hi {
					t.Fatalf("first retransmit after at least %v, want at most %v", w, hi)
				}
			})
		})
	}
}

// Once the initiator has been quiet for its active threshold, the next
// retransmission falls back to its idle interval (matter.js
// Session.ts:150-152 isPeerActive, re-evaluated per transmission by
// MRP.ts:181).
func TestHandshakeRetransmitFallsBackToIdleAfterTheActiveThreshold(t *testing.T) {
	t.Parallel()
	rx := time.Unix(1_000_000, 0)
	peerTiming := newHandshakePeerTiming(&sessionparams.Parameters{
		SessionIdleInterval: 2000, SessionActiveInterval: 100, SessionActiveThreshold: 1000,
	}, rx)
	tr := newTestTracker(nil, nil)
	tr.trackUnsecured(7, onExchange(9), []byte{1}, routeOf(&net.UDPAddr{IP: net.IPv6loopback, Port: 5540}), rx, peerTiming)
	p := tr.findLocked(0, 7)
	lo, hi := firstWaitRange(100 * time.Millisecond)
	if w := p.nextSendAt.Sub(rx); w < lo || w > hi {
		t.Fatalf("first wait %v, want %v to %v", w, lo, hi)
	}
	late := rx.Add(1500 * time.Millisecond)
	tr.Tick(late, func(peerRoute, []byte) error { return nil })
	lo, hi = firstWaitRange(2000 * time.Millisecond)
	if w := p.nextSendAt.Sub(late); w < lo || w > hi {
		t.Fatalf("wait after the threshold %v, want the idle range %v to %v", w, lo, hi)
	}
}

// TestHandshakeRetransmitClampsUnauthenticatedIntervals (review II, owner
// decision 45): the intervals an initiator states before it authenticated
// pace the handshake reply only up to sessionparams.MaxUnauthenticatedInterval
// — the bound the controller side applies (sessionparams.ClampUnauthenticated)
// — so a stated 0xFFFFFFFF ms does not push the reply's retransmission
// weeks away. The secure session keeps the values as stated.
func TestHandshakeRetransmitClampsUnauthenticatedIntervals(t *testing.T) {
	t.Parallel()
	rx := time.Unix(1_000_000, 0)
	stated := &sessionparams.Parameters{
		SessionIdleInterval: 0xFFFFFFFF, SessionActiveInterval: 0xFFFFFFFF,
	}
	peerTiming := handshakePeerTimingOf(stated, rx)
	bound := time.Duration(sessionparams.MaxUnauthenticatedInterval) * time.Millisecond
	if got := peerTiming.base(rx); got != bound {
		t.Fatalf("active base %v, want the bound %v", got, bound)
	}
	if got := peerTiming.base(rx.Add(time.Hour)); got != bound {
		t.Fatalf("idle base %v, want the bound %v", got, bound)
	}
	if stated.SessionIdleInterval != 0xFFFFFFFF || stated.SessionActiveInterval != 0xFFFFFFFF {
		t.Fatalf("the stated parameters were changed: %+v", stated)
	}
}
