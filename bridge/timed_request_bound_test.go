// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2022 Project CHIP Authors, Copyright 2019 Google LLC, Copyright 2013-2018 Nest Labs, Inc, Apache-2.0.

package bridge

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestTimedRequestsOfOneSessionAreBounded pins the bound on the timed
// interactions a session may leave waiting for their Write or Invoke:
// the one past [maxPendingTimedRequests] is answered Busy and registers
// no deadline. Before, every TimedRequest stored an entry, bounded only
// by the 16-bit exchange id space per session until the deadlines ran
// out. connectedhomeip bounds its timed handlers — a pool of
// CHIP_IM_MAX_NUM_TIMED_HANDLER = 8
// (src/lib/core/CHIPConfig.h:1010-1011 at 043d5633), node-wide — and
// answers Busy when it is exhausted
// (src/app/InteractionModelEngine.cpp:992-1002). The bound here is per
// session, so one session cannot take another's.
func TestTimedRequestsOfOneSessionAreBounded(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 95
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)

		// send drives one TimedRequest of session on exchange through the
		// receive path.
		send := func(sess *channel.Session, session uint16, exchange datatype.ExchangeID, addr udpRoute) {
			t.Helper()
			datagram := encryptIMFromPeer(t, sess, datatype.SessionID(session), message.ProtocolHeader{
				Opcode: im.OpcodeTimedRequest, ExchangeID: exchange, Initiator: true,
			}, encodeReliabilityTestTimedRequest(t, 30_000))
			if err := b.dispatch(context.Background(), datagram, addr); err != nil {
				t.Fatalf("dispatch of the TimedRequest on exchange %#x: %v", exchange, err)
			}
		}
		pending := func(session uint16) int {
			n := 0
			for range onSession(&b.routing.timedDeadlines, datatype.SessionID(session)) {
				n++
			}
			return n
		}

		for i := range maxPendingTimedRequests {
			send(peerSess, uint16(sessionID), datatype.ExchangeID(0x3000+i), peerAddr)
			_, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
			if !ok || decodeStatusResponsePayload(t, body) != contract.StatusSuccess {
				t.Fatalf("TimedRequest %d was not answered Success", i+1)
			}
		}
		if n := pending(uint16(sessionID)); n != maxPendingTimedRequests {
			t.Fatalf("pending timed requests = %d, want %d", n, maxPendingTimedRequests)
		}

		// One more on a new exchange: Busy, nothing stored.
		send(peerSess, uint16(sessionID), 0x3100, peerAddr)
		_, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("the TimedRequest past the bound was not answered")
		}
		if got := decodeStatusResponsePayload(t, body); got != contract.StatusBusy {
			t.Errorf("TimedRequest past the bound answered %v, want Busy", got)
		}
		if n := pending(uint16(sessionID)); n != maxPendingTimedRequests {
			t.Errorf("pending timed requests after the refused one = %d, want %d — it must store nothing", n, maxPendingTimedRequests)
		}

		// A TimedRequest again on an exchange that already waits is not
		// counted against the bound: it is the one the exchange's own window
		// answers InvalidAction, ending that window (matter.js
		// packages/protocol/src/protocol/MessageExchange.ts:1088-1092 at
		// effbe2151); another session's entries do not count.
		send(peerSess, uint16(sessionID), 0x3000, peerAddr)
		if _, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second); !ok || decodeStatusResponsePayload(t, body) != contract.StatusInvalidAction {
			t.Error("a TimedRequest on an exchange that already waits was not answered InvalidAction")
		}
		if n := pending(uint16(sessionID)); n != maxPendingTimedRequests-1 {
			t.Errorf("pending timed requests after the refused second one = %d, want %d", n, maxPendingTimedRequests-1)
		}
		if n := b.routing.pendingTimedRequests(sessionID+1, 0, time.Now()); n != 0 {
			t.Errorf("pending timed requests of another session = %d, want 0", n)
		}
	})
}

// TestExpiredTimedDeadlinesDoNotCountTowardTheCap: the bound counts timed
// windows still running — a session whose [maxPendingTimedRequests]
// windows all lapsed, not yet swept, gets its next TimedRequest answered
// Success.
func TestExpiredTimedDeadlinesDoNotCountTowardTheCap(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const sessionID datatype.SessionID = 96
		b, nw := newStartedBridgeNet(t)
		peerConn, peerSess, peerAddr := chunkTestPeer(t, b, nw, sessionID)
		lapsed := b.clk().Now().Add(-time.Second)
		for i := range uint16(maxPendingTimedRequests) {
			b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: datatype.ExchangeID(0x3000 + i)}, lapsed)
		}
		datagram := encryptIMFromPeer(t, peerSess, sessionID, message.ProtocolHeader{
			Opcode: im.OpcodeTimedRequest, ExchangeID: 0x3100, Initiator: true,
		}, encodeReliabilityTestTimedRequest(t, 30_000))
		if err := b.dispatch(context.Background(), datagram, peerAddr); err != nil {
			t.Fatal(err)
		}
		_, body, ok := readOneIMDatagram(t, peerConn, peerSess, time.Second)
		if !ok {
			t.Fatal("the TimedRequest was not answered")
		}
		if got := decodeStatusResponsePayload(t, body); got != contract.StatusSuccess {
			t.Fatalf("TimedRequest after %d lapsed windows answered %v, want Success", maxPendingTimedRequests, got)
		}
	})
}
