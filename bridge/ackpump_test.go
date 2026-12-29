// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package bridge

// White-box tests for the AckPump subsystem:
// owedInboundAck, dischargeOwedAck, emitStandaloneAck, runAckPumpOnce,
// and AttachAckTracker.
// Lives in package bridge (not bridge_test) to access unexported methods.
// Helpers from receive_test.go (newStartedBridge, loopbackSrc) are
// available because they share the same compilation unit.

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// buildNeedsAckProto builds a ProtocolHeader for the SecureChannel
// protocol with NeedsAck=true so owedInboundAck records an obligation.
func buildNeedsAckProto(exchangeID datatype.ExchangeID, msgCounter datatype.MessageCounter) message.ProtocolHeader {
	return message.ProtocolHeader{
		ProtocolID: mrp.SecureChannelProtocolID,
		Opcode:     uint8(mrp.SCOpcodePake1),
		ExchangeID: exchangeID,
		NeedsAck:   true,
	}
}

// buildMsgHdr builds a minimal unsecured message.Header with the given
// counter and the initiator's source node id (an unsecured message carries
// exactly one node id, matter.js MessageCodec.ts:236-241 at 2fc8945be).
func buildMsgHdr(counter datatype.MessageCounter) *message.Header {
	return &message.Header{SessionID: 0, MessageCounter: counter, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
}

// openPeerSocket opens a peer socket on n and returns it plus its
// address; the socket closes with the test.
func openPeerSocket(t *testing.T, n *memnet.Network) (*memnet.Conn, udpRoute) {
	t.Helper()
	conn := memPeer(t, n)
	return conn, udpRoute{conn.UDPAddr()}
}

// TestAckPump_NoTrackerNoOp verifies that without AttachAckTracker,
// owedInboundAck does not panic and runAckPumpOnce returns 0.
func TestAckPump_NoTrackerNoOp(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		// No AttachAckTracker call — tracker is nil.
		proto := buildNeedsAckProto(42, 1)
		hdr := buildMsgHdr(1)
		src := loopbackSrc()
		// Must not panic.
		b.owedInboundAck(inbound{src: src, hdr: hdr, proto: proto})
		// No tracker → nothing due.
		if n := b.runAckPumpOnce(time.Now()); n != 0 {
			t.Errorf("runAckPumpOnce without tracker: want 0, got %d", n)
		}
	})
}

// TestAckPump_OweAndEmit verifies that after wiring a tracker (delay=0),
// owedInboundAck records an obligation and runAckPumpOnce emits exactly
// one StandaloneAck datagram to the peer socket.
func TestAckPump_OweAndEmit(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0) // delay=0 → immediately due
		b.AttachAckTracker(tracker)

		// Open a peer socket that will receive the StandaloneAck.
		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		const (
			exchangeID datatype.ExchangeID     = 7
			msgCounter datatype.MessageCounter = 0xABCD
		)
		proto := buildNeedsAckProto(exchangeID, msgCounter)
		hdr := buildMsgHdr(msgCounter)

		b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})

		n := b.runAckPumpOnce(time.Now())
		if n != 1 {
			t.Fatalf("runAckPumpOnce: want 1, got %d", n)
		}

		// Receive the datagram from the peer socket.
		if err := peerConn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		nRead, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v (no StandaloneAck datagram received)", err)
		}
		datagram := buf[:nRead]

		// Parse the Message Header.
		rxHdr, hdrLen, err := message.UnmarshalHeader(datagram)
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if rxHdr.SessionID != 0 {
			t.Errorf("SessionID = %d, want 0", rxHdr.SessionID)
		}

		// Parse the Protocol Header.
		rxProto, _, err := message.UnmarshalProtocolHeader(datagram[hdrLen:])
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if mrp.SCOpcode(rxProto.Opcode) != mrp.StandaloneAckOpcode {
			t.Errorf("Opcode = 0x%02X, want StandaloneAckOpcode (0x%02X)", rxProto.Opcode, mrp.StandaloneAckOpcode)
		}
		if rxProto.ProtocolID != mrp.SecureChannelProtocolID {
			t.Errorf("ProtocolID = 0x%04X, want SecureChannelProtocolID (0x%04X)", rxProto.ProtocolID, mrp.SecureChannelProtocolID)
		}
		if !rxProto.HasAck {
			t.Error("HasAck = false, want true")
		}
		if rxProto.AckCounter != msgCounter {
			t.Errorf("AckCounter = %d, want %d", rxProto.AckCounter, msgCounter)
		}
	})
}

// TestAckPump_EchoesPeerSourceNodeID verifies that when the inbound
// reliable message carried HasSourceNodeID=true, the synthesised
// StandaloneAck echoes the value as DestNodeID (Matter §4.13.2.1):
// connectedhomeip drops an unsecured message that names neither node id
// ("Received malformed unsecure packet", SessionManager.cpp:863-869 at
// 043d5633). Same rule sendReply enforces for piggybacked ACKs.
func TestAckPump_EchoesPeerSourceNodeID(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		const (
			exchangeID datatype.ExchangeID     = 21
			msgCounter datatype.MessageCounter = 0xDEAD
			peerNodeID datatype.NodeID         = 0xE6834AF097E578C1 // chip-tool-style ephemeral
		)
		proto := buildNeedsAckProto(exchangeID, msgCounter)
		hdr := &message.Header{
			SessionID:       0,
			MessageCounter:  msgCounter,
			HasSourceNodeID: true,
			SourceNodeID:    uint64(peerNodeID),
		}

		b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})
		if n := b.runAckPumpOnce(time.Now()); n != 1 {
			t.Fatalf("runAckPumpOnce: want 1, got %d", n)
		}

		if err := peerConn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		nRead, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v", err)
		}
		rxHdr, _, err := message.UnmarshalHeader(buf[:nRead])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if rxHdr.DestSize != message.DestNodeID {
			t.Errorf("DestSize = %d, want DestNodeID(%d)", rxHdr.DestSize, message.DestNodeID)
		}
		if datatype.NodeID(rxHdr.DestNodeID) != peerNodeID {
			t.Errorf("DestNodeID = 0x%X, want 0x%X", rxHdr.DestNodeID, peerNodeID)
		}
	})
}

// TestAckPump_SourceFromTheInboundDestination: a peer that addressed the
// bridge by node id without naming a source — the responder of a CASE the
// bridge initiated — gets its StandaloneAck from that node id as the
// source, so the unsecured acknowledgement carries exactly one node id
// (matter.js MessageCodec.ts:236-241 at 2fc8945be, "Unsecured message must
// have either a source or a destination node id"; the bridge's own parser
// refuses the other shapes with ErrUnsecuredNodeIDs).
func TestAckPump_SourceFromTheInboundDestination(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)
		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()
		const (
			exchangeID datatype.ExchangeID     = 22
			msgCounter datatype.MessageCounter = 0xBEEF
			ourNodeID  datatype.NodeID         = 0x1122334455667788
		)
		proto := buildNeedsAckProto(exchangeID, msgCounter)
		hdr := &message.Header{SessionID: 0, MessageCounter: msgCounter, DestSize: message.DestNodeID, DestNodeID: uint64(ourNodeID)}
		b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})
		if n := b.runAckPumpOnce(time.Now()); n != 1 {
			t.Fatalf("runAckPumpOnce: want 1, got %d", n)
		}
		if err := peerConn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		nRead, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v", err)
		}
		ack, _, err := message.UnmarshalHeader(buf[:nRead])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if !ack.HasSourceNodeID || datatype.NodeID(ack.SourceNodeID) != ourNodeID || ack.DestSize != message.DestNone {
			t.Errorf("ack header = %+v, want source %#x and no destination", ack, ourNodeID)
		}
	})
}

// TestAckPump_Discharge verifies that after dischargeOwedAck removes an
// obligation, runAckPumpOnce returns 0 (nothing to emit).
func TestAckPump_Discharge(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		const (
			exchangeID datatype.ExchangeID     = 11
			msgCounter datatype.MessageCounter = 99
		)
		proto := buildNeedsAckProto(exchangeID, msgCounter)
		hdr := buildMsgHdr(msgCounter)

		b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})
		// Discharge before pump fires — simulates a piggybacked ACK on a reply.
		// buildMsgHdr always sets SessionID 0, matching owedInboundAck's key.
		b.dischargeOwedAck(mrp.ExchangeKey{SessionID: 0, ExchangeID: exchangeID, Initiator: true})

		if n := b.runAckPumpOnce(time.Now()); n != 0 {
			t.Errorf("runAckPumpOnce after Discharge: want 0, got %d", n)
		}
	})
}

// TestAckPump_SessionScopedExchangeCollision verifies that two inbound
// reliable messages carrying different SessionIDs on the SAME ExchangeID
// are tracked as independent obligations, and that dischargeOwedAck for one
// session leaves the other session's obligation AND reply-target intact.
// Exchange IDs are picked independently by every peer, so two controllers
// (or an old and a new CASE session of the same controller) can share an
// exchange ID. matter.js looks an exchange up within its session
// (this.#exchanges.get(session)?.get(exchangeIndex), ExchangeManager.ts:400
// at 2fc8945be).
func TestAckPump_SessionScopedExchangeCollision(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		// Session 0 (unsecured/PASE pre-fabric) — this is the survivor and the
		// only one that can actually round-trip over UDP without a wired
		// operational session, so it doubles as proof-of-emission.
		peerSurvivor, addrSurvivor := openPeerSocket(t, nw)
		defer peerSurvivor.Close()
		// Session 99 — discharged before the pump runs; its socket must never
		// see a datagram.
		peerDischarged, addrDischarged := openPeerSocket(t, nw)
		defer peerDischarged.Close()

		const (
			exchangeID       datatype.ExchangeID     = 30
			survivorSession  uint16                  = 0
			dischargeSession uint16                  = 99
			survivorCounter  datatype.MessageCounter = 0x1111
			dischargeCounter datatype.MessageCounter = 0x2222
		)

		protoSurvivor := buildNeedsAckProto(exchangeID, survivorCounter)
		hdrSurvivor := buildMsgHdr(survivorCounter) // SessionID 0
		protoDischarged := buildNeedsAckProto(exchangeID, dischargeCounter)
		hdrDischarged := &message.Header{SessionID: datatype.SessionID(dischargeSession), MessageCounter: dischargeCounter}

		b.owedInboundAck(inbound{src: addrSurvivor, hdr: hdrSurvivor, proto: protoSurvivor})
		b.owedInboundAck(inbound{src: addrDischarged, hdr: hdrDischarged, proto: protoDischarged})

		if got := tracker.Pending(); got != 2 {
			t.Fatalf("Pending() = %d after two sessions on the same exchange, want 2", got)
		}

		// Discharge session 99's obligation — session 0's must survive intact.
		b.dischargeOwedAck(mrp.ExchangeKey{SessionID: datatype.SessionID(dischargeSession), ExchangeID: exchangeID, Initiator: true})
		if got := tracker.Pending(); got != 1 {
			t.Fatalf("Pending() = %d after discharging session %d, want 1 (session %d must survive)", got, dischargeSession, survivorSession)
		}

		n := b.runAckPumpOnce(time.Now())
		if n != 1 {
			t.Fatalf("runAckPumpOnce: want 1 (only the surviving session's obligation), got %d", n)
		}

		// The discharged session's peer must never receive a datagram.
		if err := peerDischarged.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		if _, _, err := peerDischarged.ReadFromUDP(buf); err == nil {
			t.Error("discharged session's peer socket received a datagram; its reply target should be gone")
		}

		// The surviving session's peer must receive its own StandaloneAck,
		// carrying its own counter — not the discharged session's.
		if err := peerSurvivor.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		nRead, _, err := peerSurvivor.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP (surviving session): %v", err)
		}
		rxHdr, hdrLen, err := message.UnmarshalHeader(buf[:nRead])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		if rxHdr.SessionID != datatype.SessionID(survivorSession) {
			t.Errorf("SessionID = %d, want %d", rxHdr.SessionID, survivorSession)
		}
		rxProto, _, err := message.UnmarshalProtocolHeader(buf[hdrLen:nRead])
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if rxProto.AckCounter != survivorCounter {
			t.Errorf("AckCounter = 0x%X, want 0x%X (surviving session's own counter)", rxProto.AckCounter, survivorCounter)
		}
	})
}

// TestAckPumpStandaloneAckCarriesTheBridgeExchangeRole pins the
// Initiator flag of a synthesised StandaloneAck to the bridge's role on
// the exchange, which is the inverse of the inbound message's flag. The
// ongoing-subscription path opens its own exchange
// ([Bridge.sendInitiatedReport]), so the controller's IM StatusResponse
// arrives with Initiator=false and the ack the pump answers with must
// carry Initiator=true. An ack whose flag does not invert the peer's is
// discarded as unsolicited — chip's ExchangeContext::MatchExchange
// requires `payloadHeader.IsInitiator() != IsInitiator()`
// (src/messaging/ExchangeContext.cpp:384) and matter.js finds an exchange
// by an index that carries the inbound role (exchangeIndex from
// isInitiatorMessage, ExchangeManager.ts:397-400 at 2fc8945be) — leaving
// the StatusResponse unacked until the peer's retransmit cap fires.
// matter.js stamps every message it sends, standalone acks included, with
// the exchange's own role (isInitiatorMessage: this.isInitiator,
// MessageExchange.ts:790 at 2fc8945be).
func TestAckPumpStandaloneAckCarriesTheBridgeExchangeRole(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		peerInitiator bool
		wantInitiator bool
	}{
		{
			name:          "peer opened the exchange",
			peerInitiator: true,
			wantInitiator: false,
		},
		{
			name:          "bridge opened the exchange",
			peerInitiator: false,
			wantInitiator: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				b.AttachAckTracker(mrp.NewAckTracker(0))

				peerConn, peerAddr := openPeerSocket(t, nw)
				defer peerConn.Close()

				const (
					exchangeID datatype.ExchangeID     = 64
					msgCounter datatype.MessageCounter = 0x4242
				)
				proto := buildNeedsAckProto(exchangeID, msgCounter)
				proto.Initiator = tc.peerInitiator
				b.owedInboundAck(inbound{src: peerAddr, hdr: buildMsgHdr(msgCounter), proto: proto})
				if n := b.runAckPumpOnce(time.Now()); n != 1 {
					t.Fatalf("runAckPumpOnce: want 1, got %d", n)
				}

				if err := peerConn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
					t.Fatalf("SetReadDeadline: %v", err)
				}
				buf := make([]byte, 512)
				nRead, _, err := peerConn.ReadFromUDP(buf)
				if err != nil {
					t.Fatalf("ReadFromUDP: %v", err)
				}
				_, hdrLen, err := message.UnmarshalHeader(buf[:nRead])
				if err != nil {
					t.Fatalf("UnmarshalHeader: %v", err)
				}
				rxProto, _, err := message.UnmarshalProtocolHeader(buf[hdrLen:nRead])
				if err != nil {
					t.Fatalf("UnmarshalProtocolHeader: %v", err)
				}
				if rxProto.Initiator != tc.wantInitiator {
					t.Errorf("StandaloneAck Initiator = %v, want %v (inbound Initiator=%v)",
						rxProto.Initiator, tc.wantInitiator, tc.peerInitiator)
				}
			})
		})
	}
}

// TestAckPump_MultipleExchanges verifies that two distinct obligations
// produce two emissions from runAckPumpOnce.
func TestAckPump_MultipleExchanges(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		for i, exchangeID := range []uint16{1, 2} {
			proto := buildNeedsAckProto(datatype.ExchangeID(exchangeID), datatype.MessageCounter(100+i))
			hdr := buildMsgHdr(datatype.MessageCounter(100 + i))
			b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})
		}

		if n := b.runAckPumpOnce(time.Now()); n != 2 {
			t.Errorf("runAckPumpOnce with two exchanges: want 2, got %d", n)
		}
	})
}

// TestAckPump_NoSrcDropsObligation verifies that an obligation added
// directly to the tracker (without a src in exchangeSrcs) is drained by
// runAckPumpOnce but no UDP datagram is sent. The pump sends from
// runAckPumpOnce itself, so the bridge's own socket has written nothing
// when it returns, and no wait for a datagram is needed.
func TestAckPump_NoSrcDropsObligation(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		socket := useOwnedSocketOn(t, b, newTestNet())
		skipRequiredPortCheck(b)
		if err := b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		sock := socket()
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		// Add an obligation directly to the tracker — no src in exchangeSrcs.
		const (
			exchangeID datatype.ExchangeID     = 77
			msgCounter datatype.MessageCounter = 1234
		)
		tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: exchangeID, Initiator: false}, msgCounter, time.Now())
		before := sock.writes.Load()

		// The pass drains the obligation and sends nothing: it emitted none.
		if n := b.runAckPumpOnce(time.Now()); n != 0 {
			t.Errorf("runAckPumpOnce = %d for an obligation without a route, want 0 emitted", n)
		}
		if n := tracker.Pending(); n != 0 {
			t.Errorf("%d obligations left after the pass, want 0", n)
		}
		if sent := sock.writes.Load() - before; sent != 0 {
			t.Errorf("the pump sent %d datagram(s) for an obligation without a route; emitStandaloneAck should have dropped it", sent)
		}
	})
}

// TestTickOutboundReliable_NilListener verifies that tickOutboundReliable
// is a no-op when the bridge's listener is nil (not yet started).
func TestTickOutboundReliable_NilListener(t *testing.T) {
	t.Parallel()
	// Build an unstarted bridge — listener is nil.
	b, err := New(
		wbEmptySnapshotter,
		nil,
		Config{
			Version: versiontest.Profile(),
			Listen:  "127.0.0.1:0",
		},
		nil,
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Attach the outbound reliable tracker via AttachAckTracker which
	// also creates the outboundReliable field inside AttachAckTracker.
	tracker := mrp.NewAckTracker(0)
	b.AttachAckTracker(tracker)

	// Direct call to tickOutboundReliable with nil listener must not panic.
	if b.outboundReliable != nil {
		b.tickOutboundReliable(b.outboundReliable, time.Now())
	}
	// Nothing to assert beyond no panic.
}

// TestAckPump_ExpediteDuplicateAck verifies that expediteDuplicateAck makes
// a just-registered obligation immediately due, so the following
// runAckPumpOnce call emits its StandaloneAck without waiting out the
// piggyback grace window. The tracker is wired with
// [mrp.DefaultStandaloneAckDelay] (not 0) so the negative control is
// meaningful: a zero-delay fixture would make every obligation immediately
// due regardless of expediting, masking a regression of the underlying fix.
// Mirrors matter.js MessageExchange.ts:514-524 at 2fc8945be (duplicate +
// requiresAck → sendStandaloneAckForMessage immediately).
func TestAckPump_ExpediteDuplicateAck(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, nw := newStartedBridgeNet(t)
		tracker := mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)
		b.AttachAckTracker(tracker)

		peerConn, peerAddr := openPeerSocket(t, nw)
		defer peerConn.Close()

		const (
			exchangeID datatype.ExchangeID     = 88
			msgCounter datatype.MessageCounter = 0x4242
		)
		proto := buildNeedsAckProto(exchangeID, msgCounter)
		hdr := buildMsgHdr(msgCounter)

		b.owedInboundAck(inbound{src: peerAddr, hdr: hdr, proto: proto})

		// Negative control: the grace window has not elapsed, so an immediate
		// pump pass must emit nothing.
		if n := b.runAckPumpOnce(time.Now()); n != 0 {
			t.Fatalf("runAckPumpOnce before expedite: want 0 (grace window not elapsed), got %d", n)
		}

		// Simulate the duplicate-retransmit path: expedite, then pump.
		b.expediteDuplicateAck(mrp.ExchangeKey{SessionID: 0, ExchangeID: exchangeID, Initiator: true})
		if n := b.runAckPumpOnce(time.Now()); n != 1 {
			t.Fatalf("runAckPumpOnce after expedite: want 1, got %d", n)
		}

		if err := peerConn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		buf := make([]byte, 512)
		nRead, _, err := peerConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("ReadFromUDP: %v (no StandaloneAck datagram received)", err)
		}
		_, hdrLen, err := message.UnmarshalHeader(buf[:nRead])
		if err != nil {
			t.Fatalf("UnmarshalHeader: %v", err)
		}
		rxProto, _, err := message.UnmarshalProtocolHeader(buf[hdrLen:nRead])
		if err != nil {
			t.Fatalf("UnmarshalProtocolHeader: %v", err)
		}
		if mrp.SCOpcode(rxProto.Opcode) != mrp.StandaloneAckOpcode {
			t.Errorf("Opcode = 0x%02X, want StandaloneAckOpcode (0x%02X)", rxProto.Opcode, mrp.StandaloneAckOpcode)
		}
		if rxProto.AckCounter != msgCounter {
			t.Errorf("AckCounter = %d, want %d", rxProto.AckCounter, msgCounter)
		}
	})
}

// TestAckPump_ExpediteDuplicateAck_UnknownObligationNoOp verifies that
// expediteDuplicateAck is a no-op (no panic, nothing emitted) when called
// for a (session, exchange) pair with no pending obligation — the shape a
// duplicate arriving without a prior owedInboundAck registration would take.
func TestAckPump_ExpediteDuplicateAck_UnknownObligationNoOp(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		tracker := mrp.NewAckTracker(mrp.DefaultStandaloneAckDelay)
		b.AttachAckTracker(tracker)

		b.expediteDuplicateAck(mrp.ExchangeKey{SessionID: 0, ExchangeID: 4242, Initiator: true})
		if n := b.runAckPumpOnce(time.Now()); n != 0 {
			t.Errorf("runAckPumpOnce after expediting an unknown obligation: want 0, got %d", n)
		}
	})
}

// TestAckPump_PeerAckLeavesTheAckTheBridgeOwes: a peer's acknowledgement
// on an exchange — a StandaloneAck that acknowledges the bridge's message
// — does not discharge the acknowledgement the bridge owes on that
// exchange: the AckTracker AttachAckTracker wires holds the bridge's own
// acknowledgements, which only the bridge's own acknowledgement ends.
func TestAckPump_PeerAckLeavesTheAckTheBridgeOwes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		tracker := mrp.NewAckTracker(0)
		b.AttachAckTracker(tracker)

		const (
			exchangeID datatype.ExchangeID     = 55
			msgCounter datatype.MessageCounter = 500
		)

		// The bridge owes an acknowledgement on the exchange. The inbound
		// StandaloneAck below carries Initiator=false (the peer is responding
		// on an exchange WE opened), so our role on that exchange is
		// initiator=true — the obligation is keyed the same way.
		tracker.Owe(mrp.ExchangeKey{SessionID: 0, ExchangeID: exchangeID, Initiator: true}, msgCounter, time.Now())
		if tracker.Pending() != 1 {
			t.Fatalf("pre-condition: tracker.Pending() = %d, want 1", tracker.Pending())
		}

		proto := message.ProtocolHeader{
			ProtocolID: mrp.SecureChannelProtocolID,
			Opcode:     uint8(mrp.StandaloneAckOpcode),
			ExchangeID: exchangeID,
			HasAck:     true,
			AckCounter: msgCounter,
		}
		hdr := buildMsgHdr(1)
		_ = b.dispatchSecureChannel(inbound{src: loopbackSrc(), hdr: hdr, proto: proto}, nil)

		if tracker.Pending() != 1 {
			t.Errorf("tracker.Pending() = %d after the peer's acknowledgement; want 1 — the acknowledgement the bridge owes is still owed", tracker.Pending())
		}
	})
}

// startIdlePump runs the ACK pump of a bridge on a fake clock with an
// attached tracker (delay 0) and waits until it is idle; call it inside a
// synctest bubble.
func startIdlePump(t *testing.T) (*Bridge, *clocktest.Fake, *mrp.AckTracker) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC))
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0", Clock: fake}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tracker := mrp.NewAckTracker(0)
	b.AttachAckTracker(tracker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.runAckPump(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("an idle pump holds timers %v", armed)
	}
	return b, fake, tracker
}

// requireTicker fails unless the pump's ticker is armed, now — in the
// producer's call, before the pump goroutine ran (wakeAckPump).
func requireTicker(t *testing.T, fake *clocktest.Fake, what string) {
	t.Helper()
	if armed := fake.Armed(); !slices.Contains(armed, ackPumpInterval) {
		t.Fatalf("%s left the pump idle: armed %v, want its %v ticker", what, armed, ackPumpInterval)
	}
}

// TestAckPump_SleepsWhileIdle: with nothing owed, tracked or timed the
// pump holds no ticker, so an idle node does not wake every
// ackPumpInterval and a fake clock moves to its next real deadline; an
// owed acknowledgement re-arms it in the producer's own call, the
// obligation goes out at the next tick, and the pump sleeps again.
func TestAckPump_SleepsWhileIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, fake, tracker := startIdlePump(t)
		b.owedInboundAck(inbound{src: loopbackSrc(), hdr: buildMsgHdr(9), proto: buildNeedsAckProto(9, 9)})
		requireTicker(t, fake, "an owed acknowledgement")
		fake.Advance(ackPumpInterval)
		synctest.Wait()
		if tracker.Pending() != 0 {
			t.Fatalf("%d obligations left after the tick", tracker.Pending())
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the pump holds timers %v once the work is done", armed)
		}
	})
}

// TestAckPump_TrackedMessageWakesThePump: a reliable message tracked for
// retransmission re-arms an idle pump (outboundReliableTracker.track).
func TestAckPump_TrackedMessageWakesThePump(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, fake, _ := startIdlePump(t)
		b.outboundReliable.Track(1, 0x10, 7, []byte{1}, loopbackSrc(), fake.Now())
		requireTicker(t, fake, "a tracked reliable message")
	})
}

// TestAckPump_TimedRequestWakesThePump: a timed deadline re-arms an idle
// pump, whose sweep reclaims it when the follow-up never comes
// (dispatchTimedRequest).
func TestAckPump_TimedRequestWakesThePump(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, fake, _ := startIdlePump(t)
		hdr := &message.Header{SessionID: 0x20, MessageCounter: 5}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeTimedRequest, ExchangeID: 11, Initiator: true, NeedsAck: true}
		_ = b.dispatchTimedRequest(inbound{src: loopbackSrc(), hdr: hdr, proto: proto}, im.TimedRequest{TimeoutMs: 1000})
		requireTicker(t, fake, "a timed deadline")
	})
}

// TestUnsecuredStandaloneAckCarriesOneNodeID: a standalone acknowledgement
// on the unsecured session carries exactly one node id — the peer's source
// as the destination (also when it named a destination too), or, when the
// peer named only a destination, that as the source.
func TestUnsecuredStandaloneAckCarriesOneNodeID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		hdr      message.Header
		wantDest bool
		node     datatype.NodeID
	}{
		{"peer named its source", message.Header{MessageCounter: 0x4242, HasSourceNodeID: true, SourceNodeID: 0x5A5A}, true, 0x5A5A},
		{"peer named only a destination", message.Header{MessageCounter: 0x4242, DestSize: message.DestNodeID, DestNodeID: 0x7777}, false, 0x7777},
		{"peer named both", message.Header{MessageCounter: 0x4242, HasSourceNodeID: true, SourceNodeID: 0x5A5A, DestSize: message.DestNodeID, DestNodeID: 0x7777}, true, 0x5A5A},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeNet(t)
				b.AttachAckTracker(mrp.NewAckTracker(0))
				peerConn, peerAddr := openPeerSocket(t, nw)
				defer peerConn.Close()
				b.owedInboundAck(inbound{src: peerAddr, hdr: &c.hdr, proto: buildNeedsAckProto(88, c.hdr.MessageCounter)})
				if n := b.runAckPumpOnce(time.Now().Add(time.Second)); n != 1 {
					t.Fatalf("runAckPumpOnce = %d, want 1", n)
				}
				_ = peerConn.SetReadDeadline(time.Now().Add(time.Second))
				buf := make([]byte, 512)
				n, _, err := peerConn.ReadFromUDP(buf)
				if err != nil {
					t.Fatal(err)
				}
				got, _, err := message.UnmarshalHeader(buf[:n])
				if err != nil {
					t.Fatal(err)
				}
				hasDest := got.DestSize == message.DestNodeID
				if hasDest != c.wantDest || got.HasSourceNodeID == c.wantDest {
					t.Fatalf("destination %v, source %v; want exactly the %s", hasDest, got.HasSourceNodeID, map[bool]string{true: "destination", false: "source"}[c.wantDest])
				}
				if id := map[bool]uint64{true: got.DestNodeID, false: got.SourceNodeID}[c.wantDest]; datatype.NodeID(id) != c.node {
					t.Fatalf("node id %#x, want %#x", id, c.node)
				}
			})
		})
	}
}

// TestAckPump_RestsUntilARetransmission: with one reliable message waiting
// for its acknowledgement the pump's next tick is that message's
// retransmission, not ackPumpInterval on; an acknowledgement owed meanwhile
// brings it back to the grid.
func TestAckPump_RestsUntilARetransmission(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, fake, tracker := startIdlePump(t)
		sent := b.clk().Now()
		b.outboundReliable.Track(9, 1, 9, []byte{1}, loopbackSrc(), sent)
		requireTicker(t, fake, "a tracked message")
		fake.Advance(ackPumpInterval)
		synctest.Wait()
		due, ok := b.outboundReliable.nextDue()
		if !ok {
			t.Fatal("nothing due with a message in flight")
		}
		rest := fake.Armed()[0]
		if at := fake.Now().Add(rest); at.Before(due) || at.Sub(due) >= ackPumpInterval {
			t.Fatalf("the next tick at %v, the retransmission due at %v", at.Sub(sent), due.Sub(sent))
		}
		if rest <= 2*ackPumpInterval {
			t.Fatalf("the pump ticks on in %v", rest)
		}
		fake.Advance(ackPumpInterval + ackPumpInterval/5)
		tracker.Owe(mrp.ExchangeKey{SessionID: 1, ExchangeID: 3}, 4, fake.Now())
		b.wakeAckPump()
		if got, want := fake.Armed()[0], ackPumpInterval-ackPumpInterval/5; got != want {
			t.Errorf("woken: the next tick in %v, want the grid's %v", got, want)
		}
	})
}

// wakingPeer is a peer whose retransmission base falls once it is awake.
type wakingPeer struct {
	*OperationalSessionLookup // nil: knows no session

	sid  datatype.SessionID
	base *atomic.Int64
}

func (p wakingPeer) Lookup(id datatype.SessionID) (*channel.Session, bool) { return nil, id == p.sid }

func (p wakingPeer) PeerMRPSchedule(id datatype.SessionID) (operational.PeerSchedule, bool) {
	return operational.PeerSchedule{Idle: time.Duration(p.base.Load()), Active: 300 * time.Millisecond, Threshold: 200 * time.Millisecond}, id == p.sid
}

// TestAckPump_LivenessKickWakesThePump: the kick schedules the outstanding
// message anew at the interval the peer has now. When that is sooner than the
// retransmission the pump rests for, the pump comes back to its grid.
func TestAckPump_LivenessKickWakesThePump(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, fake, _ := startIdlePump(t)
		nw := newTestNet()
		peer := wakingPeer{sid: 0x0E30, base: new(atomic.Int64)}
		peer.base.Store(int64(7 * time.Second))
		b.mu.Lock()
		b.listener, b.sessions = memListener(t, nw), peer
		b.mu.Unlock()
		kick := &exchangeKick{bdx: true, hasAck: true, ackCounter: 10}
		if err := b.outboundReliable.trackKickable(500, peer.sid, 1, false, []byte{1}, silentPeer(t, nw), fake.Now(), 0, kick); err != nil {
			t.Fatal(err)
		}
		b.outboundReliable.markSent(peer.sid, 500, fake.Now())
		fake.Advance(ackPumpInterval)
		synctest.Wait()
		fake.Advance(time.Second)
		if rest := fake.Armed()[0]; rest <= time.Second {
			t.Fatalf("the pump rests for %v only, before the kick", rest)
		}
		peer.base.Store(int64(300 * time.Millisecond))
		hdr := &message.Header{SessionID: peer.sid, MessageCounter: 10}
		if !b.kickForLiveness(hdr, message.ProtocolHeader{Initiator: true, ExchangeID: 1, ProtocolID: 2, NeedsAck: true}) {
			t.Fatal("no kick")
		}
		if rest := fake.Armed()[0]; rest > ackPumpInterval {
			t.Errorf("after the kick the pump rests for %v", rest)
		}
	})
}

// TestAckPump_DropsAnExpiredPairingsRepliesAtItsEnd: the pump comes back when
// the PASE claim ends, not at the next retransmission of what the pairing sent,
// and rests again afterwards though nobody took the claim.
func TestAckPump_DropsAnExpiredPairingsRepliesAtItsEnd(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b, fake, _ := startIdlePump(t)
		nw := newTestNet()
		b.mu.Lock()
		b.listener = memListener(t, nw)
		b.mu.Unlock()
		if !b.claimPaseInFlight(scKey(0x5104)) {
			t.Fatal("the pairing did not get the claim")
		}
		fake.Advance(pasePairingTimeout - 300*time.Millisecond)
		// The reply is due again long after the claim's end.
		slow := &handshakePeerTiming{idle: 4 * time.Second, active: 4 * time.Second, threshold: 4 * time.Second, activeAt: fake.Now()}
		b.outboundReliable.trackUnsecured(7, scKey(0x5104), []byte{1}, silentPeer(t, nw), fake.Now(), slow)
		for range 8 {
			fake.Advance(ackPumpInterval)
			synctest.Wait()
		}
		if at, ok := b.outboundReliable.nextDue(); ok {
			t.Errorf("a reply of the ended pairing waits on, due in %v", at.Sub(fake.Now()))
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Errorf("the pump holds timers %v with nothing left", armed)
		}
	})
}
