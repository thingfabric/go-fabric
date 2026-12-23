// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// sessionStateCounts counts what the bridge still holds for sessionID:
// outbound reliable entries, timed deadlines and exchange reply routes.
func sessionStateCounts(b *Bridge, sessionID datatype.SessionID) (outbound, timed, routes int) {
	b.outboundReliable.mu.Lock()
	for _, e := range b.outboundReliable.entriesLocked() {
		if e.exchange.SessionID == sessionID {
			outbound++
		}
	}
	b.outboundReliable.mu.Unlock()
	for range onSession(&b.routing.timedDeadlines, sessionID) {
		timed++
	}
	for range onSession(&b.routing.exchangeSrcs, sessionID) {
		routes++
	}
	return outbound, timed, routes
}

// TestSessionClosedPurgesTheSessionsState: the close of a session — every
// close path reaches SessionClosed — drops all the bridge holds for it:
// its outbound reliable entries (nothing it sent is retransmitted any
// more), its timed deadlines, its exchange reply
// routes and the ack obligations they route. Another session's state
// stays. Review II, R2-P2-sess-06 and R2-P2-sess-10 (S-21).
func TestSessionClosedPurgesTheSessionsState(t *testing.T) {
	t.Parallel()
	const closing, other uint16 = 7, 8
	const exchangeID datatype.ExchangeID = 0x0042
	b := newUnstartedBridge(t)
	tracker := mrp.NewAckTracker(time.Hour) // obligations only; no pump
	b.AttachAckTracker(tracker)
	peer := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5540}
	now := b.clk().Now()

	for _, sid := range []uint16{closing, other} {
		b.outboundReliable.Track(100, datatype.SessionID(sid), exchangeID, []byte{0x01}, routeOf(peer), now)
		b.routing.timedDeadlines.Store(mrp.ExchangeKey{SessionID: datatype.SessionID(sid), ExchangeID: exchangeID}, now.Add(time.Minute))
		b.owedInboundAck(inbound{src: routeOf(peer), hdr: &message.Header{SessionID: datatype.SessionID(sid), MessageCounter: 700}, proto: message.ProtocolHeader{ProtocolID: mrp.SecureChannelProtocolID, ExchangeID: exchangeID, Initiator: true, NeedsAck: true}})
	}
	b.SessionClosed(datatype.SessionID(closing))

	if o, td, r := sessionStateCounts(b, datatype.SessionID(closing)); o != 0 || td != 0 || r != 0 {
		t.Fatalf("closed session still holds %d outbound entries, %d timed deadlines, %d reply routes", o, td, r)
	}
	if tracker.Owes(mrp.ExchangeKey{SessionID: datatype.SessionID(closing), ExchangeID: exchangeID, Initiator: false}) {
		t.Fatal("closed session still owes its ack obligation")
	}
	if o, td, r := sessionStateCounts(b, datatype.SessionID(other)); o != 1 || td != 1 || r != 1 {
		t.Fatalf("other session holds %d outbound entries, %d timed deadlines, %d reply routes; want 1 of each", o, td, r)
	}
	if !tracker.Owes(mrp.ExchangeKey{SessionID: datatype.SessionID(other), ExchangeID: exchangeID, Initiator: false}) {
		t.Fatal("the other session's ack obligation went with the closed one")
	}
}
