// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The reply route of an exchange (routing.exchangeSrcs) exists for the
// ack pump: it is where the standalone ack of an owed obligation goes.
// dischargeOwedAck and the pump release it with the obligation, and so
// must the paths that piggyback the owed ack through Discharge: a route
// they left behind would stay until its session is evicted — one per
// Subscribe exchange, whose SubscribeResponse is the last reliable
// message and is answered by a standalone ack that stores nothing.

// routesOfExchange counts the reply routes held for (session, exchange),
// either role.
func routesOfExchange(b *Bridge, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) int {
	n := 0
	for key := range onSession(&b.routing.exchangeSrcs, sessionID) {
		if key.ExchangeID == exchangeID {
			n++
		}
	}
	return n
}

// TestPiggybackedAckReleasesTheReplyRoute: the two helpers that take an
// owed ack for a piggyback release the route with it.
func TestPiggybackedAckReleasesTheReplyRoute(t *testing.T) {
	t.Parallel()
	// Each subtest runs in a bubble of its own, with a bridge of its own.
	start := func(t *testing.T) (*Bridge, udpRoute) {
		t.Helper()
		b, nw := newStartedBridgeNet(t)
		b.mu.Lock()
		b.ackTracker = mrp.NewAckTracker(time.Hour) // obligations only; no pump
		b.mu.Unlock()
		peerConn, peerAddr := openPeerSocket(t, nw)
		t.Cleanup(func() { _ = peerConn.Close() })
		return b, peerAddr
	}

	t.Run("refreshAckCounter", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, peerAddr := start(t)
			const exchangeID datatype.ExchangeID = 21
			b.owedInboundAck(inbound{src: peerAddr, hdr: buildMsgHdr(700), proto: buildNeedsAckProto(exchangeID, 700)})
			if n := routesOfExchange(b, 0, exchangeID); n != 1 {
				t.Fatalf("routes after the inbound message = %d, want 1", n)
			}
			hdr := message.Header{SessionID: 0, MessageCounter: 1}
			b.refreshAckCounter(&hdr, mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: exchangeID, Initiator: true})
			if hdr.MessageCounter != 700 {
				t.Fatalf("refreshed counter = %d, want 700", hdr.MessageCounter)
			}
			if n := routesOfExchange(b, 0, exchangeID); n != 0 {
				t.Errorf("routes after the ack was taken for a piggyback = %d, want 0 — nothing is owed on the exchange", n)
			}
		})
	})
	t.Run("piggybackOwedAck", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			b, peerAddr := start(t)
			const exchangeID datatype.ExchangeID = 22
			b.owedInboundAck(inbound{src: peerAddr, hdr: buildMsgHdr(701), proto: buildNeedsAckProto(exchangeID, 701)})
			got := b.piggybackOwedAck(reportSend{subTarget: subTarget{sessionID: 0}, exchangeID: exchangeID})
			if !got.hasAck || got.ackCounter != 701 {
				t.Fatalf("piggyback = (%v, %d), want (true, 701)", got.hasAck, got.ackCounter)
			}
			if n := routesOfExchange(b, 0, exchangeID); n != 0 {
				t.Errorf("routes after the ack was taken for a piggyback = %d, want 0 — nothing is owed on the exchange", n)
			}
		})
	})
}

// TestSubscribeExchangeLeavesNoReplyRoute drives a whole Subscribe over
// the receive path: SubscribeRequest, the priming ReportData, the peer's
// StatusResponse, the SubscribeResponse that piggybacks its ack. Nothing
// is owed on the exchange afterwards, so no route of it may remain.
func TestSubscribeExchangeLeavesNoReplyRoute(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const (
			sessionID  datatype.SessionID  = 91
			exchangeID datatype.ExchangeID = 0x2191
		)
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		b.AttachAckTracker(mrp.NewAckTracker(time.Hour)) // attached after Start: no pump
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markPASE(b, sessionID)

		// One reportable attribute of the first bridged endpoint: a report
		// of one chunk.
		var paths []im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				paths = endpointpkg.ReportablePaths(ep)[:1]
				break
			}
		}
		if len(paths) != 1 {
			t.Fatal("the topology has no bridged endpoint with a reportable path")
		}
		enc := tlv.NewEncoder()
		im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: paths}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatalf("SubscribeRequest.MarshalTLV: %v", err)
		}
		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeSubscribeRequest, ExchangeID: exchangeID, Initiator: true, NeedsAck: true,
		}, payload)
		done := make(chan error, 1)
		go func() { done <- b.dispatch(context.Background(), request, peerAddr) }()

		report, _, ok := readOneIMDatagram(t, peerConn, peerSess, 5*time.Second)
		if !ok || report.Opcode != im.OpcodeReportData {
			t.Fatalf("first reply = (%v, opcode %#x), want the priming ReportData", ok, report.Opcode)
		}
		// The peer's StatusResponse acknowledges the report, as every peer's
		// message on the exchange does: an unacknowledged report holds the
		// exchange's next message back.
		reportCounter, held := pendingCounterOfExchange(b, sessionID, exchangeID)
		if !held {
			t.Fatal("the priming report waits for no acknowledgement; the test needs it tracked")
		}
		status, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: contract.StatusSuccess})
		if err != nil {
			t.Fatal(err)
		}
		answer := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeStatusResponse, ExchangeID: exchangeID, Initiator: true, NeedsAck: true,
			HasAck: true, AckCounter: datatype.MessageCounter(reportCounter),
		}, status)
		if err := b.dispatch(context.Background(), answer, peerAddr); err != nil {
			t.Fatalf("dispatch of the StatusResponse: %v", err)
		}
		response, _, ok := readOneIMDatagram(t, peerConn, peerSess, 5*time.Second)
		if !ok || response.Opcode != im.OpcodeSubscribeResponse {
			t.Fatalf("second reply = (%v, opcode %#x), want the SubscribeResponse", ok, response.Opcode)
		}
		if !response.HasAck {
			t.Fatal("the SubscribeResponse piggybacks no ack; the test needs the piggyback path")
		}
		if err := <-done; err != nil {
			t.Fatalf("dispatch of the SubscribeRequest: %v", err)
		}
		if b.ackTracker.Owes(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: false}) {
			t.Fatal("an ack is still owed on the Subscribe exchange; the test needs it piggybacked")
		}
		if n := routesOfExchange(b, sessionID, exchangeID); n != 0 {
			t.Errorf("reply routes of the finished Subscribe exchange = %d, want 0", n)
		}
	})
}

// pendingCounterOfExchange is the counter of the message of sessionID's
// exchange that waits for its acknowledgement, if one does.
func pendingCounterOfExchange(b *Bridge, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) (uint32, bool) {
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for _, e := range tracker.entriesLocked() {
		if e.exchange.SessionID == sessionID && e.exchange.ExchangeID == exchangeID {
			return uint32(e.counter), true
		}
	}
	return 0, false
}

// TestSubscribeResponseWaitsForThePrimingReportsAck: a peer whose
// StatusResponse does not acknowledge the priming report gets no
// SubscribeResponse and the subscription is not established. A message
// that does not acknowledge the exchange's outstanding reliable message
// is refused on receive, never processed (matter.js
// packages/protocol/src/protocol/MessageExchange.ts:534-538 at
// 2fc8945be). The peer's answer here is such a message, so the priming
// report's chunk wait runs out; were it processed, the reply would be
// refused at the send (:715-719).
func TestSubscribeResponseWaitsForThePrimingReportsAck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const (
			sessionID  datatype.SessionID  = 92
			exchangeID datatype.ExchangeID = 0x2192
		)
		b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
		b.AttachAckTracker(mrp.NewAckTracker(time.Hour)) // attached after Start: no pump
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		markPASE(b, sessionID)
		var paths []im.ConcreteAttributePath
		for _, ep := range b.Topology().Endpoints {
			if ep != nil && !ep.IsRoot() && !ep.IsAggregator() {
				paths = endpointpkg.ReportablePaths(ep)[:1]
				break
			}
		}
		if len(paths) != 1 {
			t.Fatal("the topology has no bridged endpoint with a reportable path")
		}
		enc := tlv.NewEncoder()
		im.SubscribeRequest{MaxIntervalCeiling: 60, AttributeRequests: paths}.MarshalTLV(enc, versiontest.IM())
		payload, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		request := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeSubscribeRequest, ExchangeID: exchangeID, Initiator: true, NeedsAck: true,
		}, payload)
		done := make(chan error, 1)
		go func() { done <- b.dispatch(context.Background(), request, peerAddr) }()
		if report, _, ok := readOneIMDatagram(t, peerConn, peerSess, 5*time.Second); !ok || report.Opcode != im.OpcodeReportData {
			t.Fatalf("first reply = (%v, opcode %#x), want the priming ReportData", ok, report.Opcode)
		}
		status, err := EncodeStatusResponse(versiontest.IM(), im.StatusResponse{Status: contract.StatusSuccess})
		if err != nil {
			t.Fatal(err)
		}
		answer := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeStatusResponse, ExchangeID: exchangeID, Initiator: true, NeedsAck: true,
		}, status)
		if err := b.dispatch(context.Background(), answer, peerAddr); !errors.Is(err, errPreviousAckMissing) {
			t.Fatalf("dispatch of the StatusResponse = %v, want errPreviousAckMissing", err)
		}
		if err := <-done; err == nil {
			t.Fatal("dispatch of the SubscribeRequest succeeded, want the priming report's wait to end without its answer")
		}
		for {
			next, _, ok := readOneIMDatagram(t, peerConn, peerSess, 200*time.Millisecond)
			if !ok {
				break
			}
			if next.ProtocolID == im.InteractionModelProtocolID {
				t.Fatalf("opcode %#x followed the unacknowledged priming report, want nothing", next.Opcode)
			}
		}
		if n := mgr.Active(); n != 0 {
			t.Errorf("mgr.Active() = %d, want 0: the subscription is not established", n)
		}
	})
}
