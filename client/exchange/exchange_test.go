// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// newUnsecured opens an unsecured session and its peer.
func newUnsecured(t *testing.T, m *Manager) (*Session, *peer) {
	t.Helper()
	return newUnsecuredOn(t, m, peerAddr)
}

// newUnsecuredOn is newUnsecured on the route r.
func newUnsecuredOn(t *testing.T, m *Manager, r route.Route) (*Session, *peer) {
	t.Helper()
	s, err := m.NewUnsecuredSession(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, &peer{m: m, s: s, counter: 100}
}

// TestExchangeIDsAreConsecutiveAndIndexedApart: initiated exchanges take
// consecutive ids, and a message with the id of one of ours that the peer
// marks as initiator is not routed to it (it is a different exchange,
// ExchangeManager.ts:171, :397-399) but acknowledged as unsolicited.
func TestExchangeIDsAreConsecutiveAndIndexedApart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		x1, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		x2, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		if x2.ID() != x1.ID()+1 {
			t.Fatalf("exchange ids %d, %d: want consecutive", x1.ID(), x2.ID())
		}
		if x1.Session() != s {
			t.Fatal("Session() is not the session the exchange was opened on")
		}
		// The peer opens its own exchange with x1's id: not ours.
		p.counter++
		hdr := message.Header{MessageCounter: p.counter, HasSourceNodeID: true, SourceNodeID: 0x5555}
		proto := message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: x1.ID(), ProtocolID: 0}
		m.HandleMessage(append(headerBytes(hdr), headerBytes(proto)...), peerAddr)
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.Initiator || !ack.proto.HasAck || ack.proto.AckCounter != p.counter ||
			ack.hdr.DestSize != message.DestNodeID || ack.hdr.DestNodeID != 0x5555 {
			t.Fatalf("unsolicited ack = %+v / %+v", ack.hdr, ack.proto)
		}
		// A reply on x1 (responder side) reaches it.
		p.reply(x1.ID(), 0, 0x21, false, nil, []byte{1})
		msg, err := x1.Next(context.Background(), ReceiveOptions{})
		if err != nil || msg.Opcode != 0x21 {
			t.Fatalf("Next = %+v, %v", msg, err)
		}
	})
}

// TestUnsolicitedMessageWithoutAckIsDropped: a peer message no exchange
// of ours takes and that asks for no ack is dropped without an answer;
// one on our unsecured session that asks for an ack is acknowledged.
func TestUnsolicitedMessageWithoutAckIsDropped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		_, p := newUnsecured(t, m)
		p.reply(0x4242, 0, 0x40, false, nil, nil)
		conn.none(t)
		c := p.reply(0x4242, 0, 0x40, true, nil, nil)
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if ack.proto.AckCounter != datatype.MessageCounter(c) || !ack.proto.Initiator || !ack.hdr.HasSourceNodeID || datatype.NodeID(ack.hdr.SourceNodeID) != p.s.NodeID() {
			t.Fatalf("ack = %+v / %+v", ack.hdr, ack.proto)
		}
		// An unsecured response for a session we do not have, and a secure
		// message for an unknown session, are dropped.
		hdr := message.Header{MessageCounter: 1, DestSize: message.DestNodeID, DestNodeID: 0x9999}
		m.HandleMessage(append(headerBytes(hdr), headerBytes(message.ProtocolHeader{NeedsAck: true})...), peerAddr)
		hdr = message.Header{SessionID: 0x3333, MessageCounter: 1}
		m.HandleMessage(append(headerBytes(hdr), 0, 0, 0, 0), peerAddr)
		m.HandleMessage([]byte{0xFF}, peerAddr)
		group := message.Header{SessionType: message.SessionGroup, DestSize: message.DestGroup, DestGroupID: 1, MessageCounter: 1, HasSourceNodeID: true, SourceNodeID: 0x5A5A}
		m.HandleMessage(headerBytes(group), peerAddr)
		conn.none(t)
	})
}

// TestSendWaitsForAckAndPiggybacksOwedAck: Send returns once the peer
// acknowledged; the acknowledgement owed for a received message rides on
// the next send (MessageExchange.ts:725-730 at 2fc8945be) and no standalone
// ack goes out.
func TestSendWaitsForAckAndPiggybacksOwedAck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, uint8(mrp.SCOpcodePBKDFParamRequest), []byte{1, 2}, SendOptions{})
		first := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		if !first.proto.Initiator || !first.proto.NeedsAck || first.proto.HasAck || first.proto.ExchangeID != x.ID() ||
			!first.hdr.HasSourceNodeID || datatype.NodeID(first.hdr.SourceNodeID) != s.NodeID() || first.hdr.SessionID != 0 {
			t.Fatalf("first message %+v / %+v", first.hdr, first.proto)
		}
		if !x.HasUnackedMessage() {
			t.Fatal("HasUnackedMessage false while waiting for the ack")
		}
		// The response acknowledges and itself asks for an ack.
		c := p.reply(x.ID(), 0, uint8(mrp.SCOpcodePBKDFParamResponse), true, counterPtr(first.hdr.MessageCounter), []byte{3})
		if err := waitErr(t, done); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if x.HasUnackedMessage() {
			t.Fatal("HasUnackedMessage true after the ack")
		}
		msg, err := x.Next(context.Background(), ReceiveOptions{})
		if err != nil || mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodePBKDFParamResponse || string(msg.Payload) != "\x03" {
			t.Fatalf("Next = %+v, %v", msg, err)
		}
		clk.Advance(100 * time.Millisecond)
		conn.none(t)
		done = sendAsync(x, uint8(mrp.SCOpcodePake1), nil, SendOptions{})
		second := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		if !second.proto.HasAck || second.proto.AckCounter != datatype.MessageCounter(c) {
			t.Fatalf("second message does not piggyback the ack of %d: %+v", c, second.proto)
		}
		// The owed ack's timer was stopped: no standalone ack follows.
		clk.Advance(mrp.DefaultStandaloneAckDelay)
		conn.none(t)
		p.reply(x.ID(), 0, uint8(mrp.StandaloneAckOpcode), false, counterPtr(second.hdr.MessageCounter), nil)
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
	})
}

// TestSecondSendWhileUnackedIsFlowError: MessageExchange.ts:715-719.
func TestSecondSendWhileUnackedIsFlowError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, nil, SendOptions{})
		first := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		if err := x.Send(context.Background(), 0x22, nil, SendOptions{}); !errors.Is(err, ErrFlow) {
			t.Fatalf("second Send = %v, want ErrFlow", err)
		}
		p.reply(x.ID(), 0, uint8(mrp.StandaloneAckOpcode), false, counterPtr(first.hdr.MessageCounter), nil)
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
	})
}

// TestDuplicateIsAckedAtOnceAndNotDelivered: a retransmitted message is
// acknowledged with a standalone ack straight away and not queued again;
// a single message gets its standalone ack after 200 ms (MRP.ts:48).
func TestDuplicateIsAckedAtOnceAndNotDelivered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, nil, SendOptions{})
		first := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		c := p.reply(x.ID(), 0, 0x21, true, counterPtr(first.hdr.MessageCounter), []byte{9})
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
		clk.Advance(mrp.DefaultStandaloneAckDelay - time.Millisecond)
		conn.none(t)
		p.replyWith(datatype.MessageCounter(c), x.ID(), 0, 0x21, true, counterPtr(first.hdr.MessageCounter), []byte{9})
		dup := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(dup.proto.Opcode) != mrp.StandaloneAckOpcode || dup.proto.AckCounter != datatype.MessageCounter(c) || dup.proto.NeedsAck || !dup.proto.Initiator {
			t.Fatalf("duplicate ack %+v", dup.proto)
		}
		clk.Advance(time.Millisecond)
		timed := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(timed.proto.Opcode) != mrp.StandaloneAckOpcode || timed.proto.AckCounter != datatype.MessageCounter(c) {
			t.Fatalf("timed ack %+v", timed.proto)
		}
		if _, err := x.Next(context.Background(), ReceiveOptions{}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := x.Next(ctx, ReceiveOptions{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("second Next = %v, want the duplicate dropped", err)
		}
	})
}

// TestSecondReliableMessageAcksTheFirstAtOnce: an owed ack still pending
// when the next reliable message arrives goes out at once
// (sendStandaloneAckForMessage, MessageExchange.ts:566-571).
func TestSecondReliableMessageAcksTheFirstAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
		first := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		c1 := p.reply(x.ID(), im.InteractionModelProtocolID, im.OpcodeReportData, true, counterPtr(first.hdr.MessageCounter), nil)
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
		p.reply(x.ID(), im.InteractionModelProtocolID, im.OpcodeReportData, true, nil, nil)
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.AckCounter != datatype.MessageCounter(c1) || ack.proto.ProtocolID != mrp.SecureChannelProtocolID {
			t.Fatalf("ack %+v", ack.proto)
		}
		// A message of a foreign protocol is dropped.
		p.reply(x.ID(), 0x0002, 0x01, false, nil, nil)
		for range 2 {
			if _, err := x.Next(context.Background(), ReceiveOptions{Timeout: time.Hour}); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestStatusReportTravelsOnSecureChannel: a StatusReport sent on an IM
// exchange carries protocol 0 (MessageExchange.ts:708-711).
func TestStatusReportTravelsOnSecureChannel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newUnsecured(t, m)
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		if err := x.Send(context.Background(), uint8(mrp.SCOpcodeStatusReport), nil, SendOptions{SuppressAck: true}); err != nil {
			t.Fatal(err)
		}
		d := decodeUnsecured(t, conn.next(t).bytes)
		if d.proto.ProtocolID != mrp.SecureChannelProtocolID || d.proto.NeedsAck {
			t.Fatalf("status report header %+v", d.proto)
		}
		if err := x.Send(context.Background(), im.OpcodeStatusResponse, nil, SendOptions{DisableMRP: true}); err != nil {
			t.Fatal(err)
		}
		d = decodeUnsecured(t, conn.next(t).bytes)
		if d.proto.ProtocolID != im.InteractionModelProtocolID || !d.proto.NeedsAck || x.HasUnackedMessage() {
			t.Fatalf("DisableMRP send %+v (unacked %v)", d.proto, x.HasUnackedMessage())
		}
	})
}

// TestRetransmissionSchedule: an unacknowledged message is sent
// MaxTransmissions times with the backoff of MRP.ts:162-190 for an idle
// peer (the unsecured session of an initiator starts idle), then the
// final wait (finalWaitTime, MessageExchange.ts:966-992), then
// PeerUnresponsiveError.
func TestRetransmissionSchedule(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var retransmitted atomic.Int32
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile(), Retransmitted: func(s *Session) {
			if s == nil || s.IsSecure() {
				t.Errorf("a retransmission of the handshake reports session %v, want the unsecured one", s)
			}
			retransmitted.Add(1)
		}})
		s, _ := newUnsecured(t, m)
		if s.IsPeerActive() {
			t.Fatal("the initiator's unsecured session starts with the peer active")
		}
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, []byte{1}, SendOptions{})
		first := conn.nextOn(t, x)
		// Idle 500 ms, jitter 0.5: 500·1.1·1.125 = 618.75 → 618, ·1.6 → 990,
		// ·2.56 → 1584, ·4.096 → 2534.4 → 2534.
		backoffs := []time.Duration{618, 618, 990, 1584, 2534}
		for i, b := range backoffs[:4] {
			clk.Advance(b * time.Millisecond)
			again := conn.next(t)
			if !bytes.Equal(again.bytes, first.bytes) {
				t.Fatalf("retransmission %d differs from the first transmission", i+1)
			}
		}
		clk.Advance(backoffs[4] * time.Millisecond)
		conn.none(t)
		// Final wait: MaxPeerResponseTime(local, 2 s) = 11229 ms less the last backoff.
		final := 11229*time.Millisecond - backoffs[4]*time.Millisecond
		got := clk.durations()
		want := []time.Duration{618 * time.Millisecond, 618 * time.Millisecond, 990 * time.Millisecond, 1584 * time.Millisecond, 2534 * time.Millisecond, final}
		if len(got) != len(want) {
			t.Fatalf("timers %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("timer %d = %v, want %v (all %v)", i, got[i], want[i], got)
			}
		}
		clk.Advance(final - time.Millisecond)
		select {
		case err := <-done:
			t.Fatalf("Send returned %v before the final wait ended", err)
		default:
		}
		clk.Advance(time.Millisecond)
		err := waitErr(t, done)
		var unresponsive *PeerUnresponsiveError
		if !errors.As(err, &unresponsive) || !errors.Is(err, ErrTransient) || unresponsive.Waited != 15039*time.Millisecond {
			t.Fatalf("Send = %v, want PeerUnresponsiveError after 15039 ms", err)
		}
		if conn.count() != MaxTransmissions || !x.HasUnackedMessage() {
			t.Fatalf("%d transmissions (unacked %v), want %d", conn.count(), x.HasUnackedMessage(), MaxTransmissions)
		}
		// Config.Retransmitted counts every transmission after the first.
		if got := retransmitted.Load(); got != MaxTransmissions-1 {
			t.Errorf("Retransmitted ran %d times, want %d", got, MaxTransmissions-1)
		}
	})
}

// TestRetransmitPending: a message that waits for its acknowledgement goes out
// at once, to where the session is now; during the final wait too, which then
// begins anew and still ends. One without a pending message, and one of an
// exchange with an address of its own, sends nothing.
func TestRetransmitPending(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spent    bool
		override route.Route
		want     int
	}{
		"between two transmissions": {want: 1},
		"the transmissions spent":   {spent: true, want: 1},
		"an address of its own":     {override: route.UDP(netip.MustParseAddrPort("[fd00::7]:5540"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
				s, _ := newUnsecured(t, m)
				told := 0
				stop := s.OnRetransmission(func() { told++ })
				defer stop()
				s.RetransmitPending()
				x, err := m.Initiate(s, mrp.SecureChannelProtocolID, Options{AddressOverride: tc.override})
				if err != nil {
					t.Fatal(err)
				}
				done := sendAsync(x, 0x20, []byte{1}, SendOptions{})
				first := conn.nextOn(t, x)
				if s.Unanswered() {
					t.Error("unanswered before a retransmission")
				}
				if tc.spent {
					for i, b := range []time.Duration{618, 618, 990, 1584} {
						clk.Advance(b * time.Millisecond)
						conn.next(t)
						synctest.Wait()
						if got := s.Unanswered(); got != (i > 0) {
							t.Errorf("unanswered %t after %d retransmissions", got, i+1)
						}
					}
					clk.Advance(2534 * time.Millisecond)
				}
				conn.none(t)
				before := told
				moved := route.UDP(netip.MustParseAddrPort("[fd00::9]:5540"))
				s.SetRoute(moved)
				s.RetransmitPending()
				synctest.Wait()
				for range tc.want {
					if again := conn.next(t); !bytes.Equal(again.bytes, first.bytes) || again.to != moved {
						t.Errorf("sent again to %v, want the same message to %v", again.to, moved)
					}
				}
				conn.none(t)
				if told-before != tc.want || s.Unanswered() != tc.spent {
					t.Errorf("told of %d retransmissions, unanswered %t; want %d", told-before, s.Unanswered(), tc.want)
				}
				if !tc.spent {
					x.Close()
					return
				}
				for range 60 {
					clk.Advance(time.Second)
					synctest.Wait()
				}
				var unresponsive *PeerUnresponsiveError
				if err := waitErr(t, done); !errors.As(err, &unresponsive) {
					t.Errorf("Send = %v, want PeerUnresponsiveError", err)
				}
				conn.none(t)
			})
		})
	}
}

// TestRetransmissionOptions: MaxRetransmissions bounds the transmissions
// (#isTransmissionBudgetSpent, MessageExchange.ts:938-942),
// MaxRetransmissionTime caps the backoff no lower than the idle interval
// and InitialRetransmissionTime is added (#backOffFor,
// MessageExchange.ts:1296-1319).
func TestRetransmissionOptions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)
		p.reply(0x9000, 0, 0x40, false, nil, nil) // the peer is now active
		if !s.IsPeerActive() {
			t.Fatal("peer not active after a message")
		}
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, nil, SendOptions{MaxRetransmissions: 2, MaxRetransmissionTime: time.Millisecond, InitialRetransmissionTime: 200 * time.Millisecond, ExpectedProcessingTime: time.Millisecond})
		conn.nextOn(t, x)
		// Active 300 ms: 300·1.1·1.125 = 371.25 → 371, +200 = 571, capped at
		// max(1 ms, idle 500 ms) = 500 ms.
		if d := clk.durations(); len(d) != 1 || d[0] != 500*time.Millisecond {
			t.Fatalf("first backoff %v, want 500ms", d)
		}
		clk.Advance(500 * time.Millisecond)
		conn.next(t)
		// Two transmissions spent; the final wait — 4229 ms + 1 ms + 5 s less
		// the last backoff — follows, then the failure.
		clk.Advance(500 * time.Millisecond)
		if d := clk.durations(); d[len(d)-1] != 8730*time.Millisecond {
			t.Fatalf("final wait %v, want 8730ms", d[len(d)-1])
		}
		clk.Advance(time.Hour)
		if err := waitErr(t, done); !errors.Is(err, ErrTransient) {
			t.Fatalf("Send = %v", err)
		}
		if conn.count() != 2 {
			t.Fatalf("%d transmissions, want 2", conn.count())
		}
	})
}

// TestSendContextCancelled: a ctx already done sends nothing; one
// cancelled while waiting stops the retransmissions and leaves the
// message unacknowledged (#endAckWait, MessageExchange.ts:853-865).
func TestSendContextCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := x.Send(ctx, 0x20, nil, SendOptions{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("Send(done ctx) = %v", err)
		}
		conn.none(t)
		ctx, cancel = context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- x.Send(ctx, 0x20, nil, SendOptions{}) }()
		conn.next(t)
		cancel()
		if err := waitErr(t, done); !errors.Is(err, context.Canceled) {
			t.Fatalf("Send = %v", err)
		}
		clk.Advance(time.Hour)
		conn.none(t)
		if !x.HasUnackedMessage() {
			t.Fatal("the cancelled message counts as acknowledged")
		}
	})
}

// armedSince waits until a timer of want was started on clock after the
// first before timers, failing with every duration started since.
func armedSince(t *testing.T, clk *fakeClock, before int, want time.Duration) {
	t.Helper()
	synctest.Wait()
	if d := clk.durations()[before:]; !slices.Contains(d, want) {
		t.Fatalf("no timer of %v started since; started %v", want, d)
	}
}

// TestNextTimeoutIsMaxPeerResponseTime: Next waits MaxPeerResponseTime of
// our own intervals plus the processing time (#nextMessage,
// MessageExchange.ts:894-920) and then fails with PeerMessageMissingError.
func TestNextTimeoutIsMaxPeerResponseTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		for _, tc := range []struct {
			ept  time.Duration
			want time.Duration
		}{
			{0, 11229 * time.Millisecond},
			{35 * time.Second, 44229 * time.Millisecond},
		} {
			before := len(clk.durations())
			done := make(chan error, 1)
			go func() {
				_, err := x.Next(context.Background(), ReceiveOptions{ExpectedProcessingTime: tc.ept})
				done <- err
			}()
			// Next's timer is among those started since before — not the last
			// one, which the manager's own work may have armed meanwhile — and
			// the wait for it is bounded as waitErr's is, not by a shorter
			// deadline a loaded host runs past (#306).
			armedSince(t, clk, before, tc.want)
			clk.Advance(tc.want)
			err := waitErr(t, done)
			var missing *PeerMessageMissingError
			if !errors.As(err, &missing) || missing.Timeout != tc.want || !errors.Is(err, ErrTransient) || !errors.Is(err, &PeerUnresponsiveError{}) {
				t.Fatalf("Next = %v", err)
			}
		}
	})
}

// TestCloseBehaviour: an unused exchange closes at once; Close acks an
// owed message at once; with a message of ours unacknowledged it waits
// for the remaining transmissions and closes on a late standalone ack
// (MessageExchange.ts:1139-1216, :556-559); a closed exchange refuses.
func TestCloseBehaviour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newUnsecured(t, m)

		unused, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		unused.Close()
		<-unused.Done()
		if err := unused.Send(context.Background(), 0x20, nil, SendOptions{}); !errors.Is(err, ErrExchangeClosed) {
			t.Fatalf("Send on closed = %v", err)
		}
		if _, err := unused.Next(context.Background(), ReceiveOptions{}); !errors.Is(err, ErrExchangeClosed) {
			t.Fatalf("Next on closed = %v", err)
		}

		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, nil, SendOptions{})
		first := decodeUnsecured(t, conn.nextOn(t, x).bytes)
		c := p.reply(x.ID(), 0, 0x40, true, counterPtr(first.hdr.MessageCounter), nil)
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
		x.Close()
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.AckCounter != datatype.MessageCounter(c) {
			t.Fatalf("Close did not ack: %+v", ack.proto)
		}
		<-x.Done()

		y, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done = sendAsync(y, 0x20, nil, SendOptions{})
		pending := decodeUnsecured(t, conn.nextOn(t, y).bytes)
		y.Close()
		select {
		case <-y.Done():
			t.Fatal("closed with a message unacknowledged")
		default:
		}
		// The close timer is the maximum of the remaining transmissions; a
		// late standalone ack closes the exchange before it ends.
		p.reply(y.ID(), 0, uint8(mrp.StandaloneAckOpcode), false, counterPtr(pending.hdr.MessageCounter), nil)
		<-y.Done()
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}

		z, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done = sendAsync(z, 0x20, nil, SendOptions{})
		conn.nextOn(t, z)
		z.Close()
		// Data arriving on a closing exchange is acked; the exchange ends
		// with its timers.
		c = p.reply(z.ID(), 0, 0x21, true, nil, nil)
		if a := decodeUnsecured(t, conn.next(t).bytes); a.proto.AckCounter != datatype.MessageCounter(c) {
			t.Fatalf("ack on closing exchange %+v", a.proto)
		}
		clk.Advance(time.Hour)
		<-z.Done()
		_ = waitErr(t, done)

		w, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done = sendAsync(w, 0x20, nil, SendOptions{})
		conn.nextOn(t, w)
		w.Abort(errors.New("shut down"))
		<-w.Done()
		if err := waitErr(t, done); err != nil {
			t.Fatalf("Send resolved by Abort = %v (matter.js resolves it, MessageExchange.ts:1231)", err)
		}
		if err := w.Send(context.Background(), 0x20, nil, SendOptions{}); err == nil || err.Error() != "exchange: exchange closed: shut down" {
			t.Fatalf("Send after Abort = %v", err)
		}
		if clk.pendingTimers() != 0 {
			t.Fatalf("%d timers left running", clk.pendingTimers())
		}
	})
}

// TestCloseTimerExpires: Close with an unacknowledged message arms the
// close timer for the remaining transmissions; the next retransmission
// timer finds the exchange closing, ends it and fails the send.
func TestCloseTimerExpires(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newUnsecured(t, m)
		x, _ := m.Initiate(s, mrp.SecureChannelProtocolID, Options{})
		done := sendAsync(x, 0x20, nil, SendOptions{})
		conn.nextOn(t, x)
		x.Close()
		x.Close()
		// Remaining transmissions 0..5 at their maximum for the idle peer:
		// 687 + 687 + 1100 + 1760 + 2816 + 4505 = 11555 ms.
		d := clk.durations()
		if d[len(d)-1] != 11555*time.Millisecond {
			t.Fatalf("close timer %v, want 11555ms", d[len(d)-1])
		}
		clk.Advance(618 * time.Millisecond) // the retransmission timer sees the exchange closing
		<-x.Done()
		if err := waitErr(t, done); !errors.Is(err, ErrTransient) {
			t.Fatalf("Send = %v", err)
		}
	})
}

// TestExchangeCapEvictsLeastRecentlyActive: a secure session keeps 30
// open exchanges; the 31st closes the least recently active one
// (#cleanupSessionExchanges, ExchangeManager.ts:587-605). The unsecured
// session is exempt.
func TestExchangeCapEvictsLeastRecentlyActive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, _ := newSecurePair(t, m, 10, false)
		xs := make([]*Exchange, 0, MaxConcurrentExchangesPerSession)
		for range MaxConcurrentExchangesPerSession {
			x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			xs = append(xs, x)
			clk.Advance(time.Millisecond)
		}
		for _, x := range xs {
			select {
			case <-x.Done():
				t.Fatal("an exchange closed below the cap")
			default:
			}
		}
		if _, err := m.Initiate(s, im.InteractionModelProtocolID, Options{}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-xs[0].Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the least recently active exchange was not closed")
		}
		u, _ := newUnsecured(t, m)
		ux := make([]*Exchange, 0, MaxConcurrentExchangesPerSession+1)
		for range MaxConcurrentExchangesPerSession + 1 {
			x, _ := m.Initiate(u, mrp.SecureChannelProtocolID, Options{})
			ux = append(ux, x)
		}
		for _, x := range ux {
			select {
			case <-x.Done():
				t.Fatal("an unsecured exchange was evicted")
			default:
			}
		}
	})
}

// TestExchangeCapHoldsForPeerOpenedExchanges: the exchanges a peer opens and
// whose answers it never acknowledges are bounded as the ones this node
// opens. The one over the bound loses its pending send, so its handler ends
// and it leaves the table; the most recent ones stay.
func TestExchangeCapHoldsForPeerOpenedExchanges(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const opened = 5 * MaxConcurrentExchangesPerSession
		m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 12, false)
		var running atomic.Int64
		m.SetProtocolHandler(im.InteractionModelProtocolID, func(x *Exchange, _ *Message) {
			running.Add(1)
			defer running.Add(-1)
			_ = x.Send(context.Background(), im.OpcodeStatusResponse, nil, SendOptions{})
		})
		for i := range opened {
			p.send(t, s.ID(), peerOpens(datatype.ExchangeID(0x100+i), im.InteractionModelProtocolID, im.OpcodeReportData, true), nil)
			synctest.Wait()
			clk.Advance(time.Millisecond)
		}
		live := s.liveExchanges()
		if len(live) != MaxConcurrentExchangesPerSession {
			t.Errorf("%d live exchanges, want %d", len(live), MaxConcurrentExchangesPerSession)
		}
		if n := running.Load(); n != MaxConcurrentExchangesPerSession {
			t.Errorf("%d handlers run, want %d", n, MaxConcurrentExchangesPerSession)
		}
		for _, x := range live {
			if x.ID() < 0x100+opened-MaxConcurrentExchangesPerSession {
				t.Errorf("exchange %#x is open, want the most recent ones only", x.ID())
			}
		}
	})
}

// TestExchangeCapCountsAClosingResponder: an exchange the peer opened whose
// handler is done, and that still waits for the acknowledgement of its last
// message, holds its place until the bound needs it.
func TestExchangeCapCountsAClosingResponder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 13, false)
		m.SetProtocolHandler(im.InteractionModelProtocolID, func(x *Exchange, _ *Message) {
			ended := make(chan struct{})
			close(ended)
			_ = x.Send(context.Background(), im.OpcodeStatusResponse, nil, SendOptions{AckWaitAbort: ended})
		})
		for i := range 2 * MaxConcurrentExchangesPerSession {
			p.send(t, s.ID(), peerOpens(datatype.ExchangeID(0x100+i), im.InteractionModelProtocolID, im.OpcodeReportData, true), nil)
			synctest.Wait()
			clk.Advance(time.Millisecond)
		}
		if n := len(s.liveExchanges()); n != MaxConcurrentExchangesPerSession {
			t.Errorf("%d live exchanges, want %d", n, MaxConcurrentExchangesPerSession)
		}
	})
}

// TestSecureSessionRoundTrip: a secure exchange encrypts under the peer's
// session id, decrypts the reply, and a duplicate is acked once.
func TestSecureSessionRoundTrip(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0101, false)
		if !s.IsSecure() || s.ID() != 0x0101 || s.PeerSessionID() != 0x7101 || s.NodeID() != 0x1111 || s.PeerNodeID() != 0x2222 ||
			s.Route() != peerAddr || !s.IsPeerActive() || s.Resumed() || s.ReportedParameters() != nil {
			t.Fatalf("session accessors: %+v", s)
		}
		if m.Session(0x0101) != s {
			t.Fatal("Session() lookup")
		}
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		done := sendAsync(x, im.OpcodeReadRequest, []byte{7}, SendOptions{})
		out := p.decode(t, conn.nextOn(t, x).bytes)
		if out.hdr.SessionID != 0x7101 || out.proto.Opcode != im.OpcodeReadRequest || string(out.payload) != "\x07" {
			t.Fatalf("secure send %+v %+v", out.hdr, out.proto)
		}
		reply := message.ProtocolHeader{NeedsAck: true, HasAck: true, AckCounter: out.hdr.MessageCounter, Opcode: im.OpcodeReportData, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID}
		raw := p.send(t, 0x0101, reply, []byte{8})
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
		m.HandleMessage(raw, peerAddr) // the duplicate
		ack := p.decode(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode {
			t.Fatalf("duplicate ack %+v", ack.proto)
		}
		if msg, err := x.Next(context.Background(), ReceiveOptions{}); err != nil || string(msg.Payload) != "\x08" {
			t.Fatalf("Next = %+v, %v", msg, err)
		}
		// A tampered datagram is dropped.
		raw[len(raw)-1] ^= 0xFF
		m.HandleMessage(raw, peerAddr)
		conn.none(t)
	})
}

// TestPeerLostHook: a send that fails on an exchange that never heard
// from the peer reports it on a secure session; a failure on a suppressed
// session or on the unsecured session does not.
func TestPeerLostHook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lost := make(chan *Session, 4)
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile(), PeerLost: func(s *Session, _ error) { lost <- s }})
		s, _ := newSecurePair(t, m, 0x0202, false)
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
		conn.nextOn(t, x)
		clk.Advance(time.Hour)
		clk.Advance(time.Hour)
		if err := waitErr(t, done); !errors.Is(err, ErrTransient) {
			t.Fatal(err)
		}
		select {
		case got := <-lost:
			if got != s {
				t.Fatal("PeerLost names another session")
			}
		default:
			t.Fatal("PeerLost not called")
		}
		quiet, _ := newSecurePair(t, m, 0x0203, true)
		y, _ := m.Initiate(quiet, im.InteractionModelProtocolID, Options{})
		before := len(clk.durations())
		next := make(chan error, 1)
		go func() {
			_, err := y.Next(context.Background(), ReceiveOptions{Timeout: time.Second})
			next <- err
		}()
		synctest.Wait()
		if len(clk.durations()) == before {
			t.Fatal("Next armed no timer")
		}
		clk.Advance(time.Second)
		if err := waitErr(t, next); !errors.Is(err, ErrTransient) {
			t.Fatalf("Next = %v, want a timeout", err)
		}
		u, _ := newUnsecured(t, m)
		z, _ := m.Initiate(u, 0, Options{})
		conn.fail = errors.New("boom")
		if err := z.Send(context.Background(), 0x20, nil, SendOptions{}); !errors.Is(err, ErrNetwork) {
			t.Fatalf("Send on failing socket = %v", err)
		}
		select {
		case <-lost:
			t.Fatal("PeerLost called for a suppressed or unsecured session")
		default:
		}
	})
}

// TestCloseSessionSendsCloseSession: a secure session is closed with an
// unacknowledged StatusReport (Success, CloseSession) on a fresh exchange
// (ExchangeManager.ts:790-800, SecureChannelMessenger.ts:199-204 at
// 2fc8945be), its exchanges end with ErrSessionClosed and it leaves the table.
func TestCloseSessionSendsCloseSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0303, false)
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		m.CloseSession(context.Background(), s)
		out := p.decode(t, conn.next(t).bytes)
		r, ok := mrp.DecodeStatusReport(out.payload)
		if !ok || mrp.SCOpcode(out.proto.Opcode) != mrp.SCOpcodeStatusReport || out.proto.NeedsAck || r.General != 0 || r.Protocol != 3 || r.ProtocolID != 0 {
			t.Fatalf("CloseSession %+v %+v", out.proto, r)
		}
		if _, err := x.Next(context.Background(), ReceiveOptions{}); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("Next after CloseSession = %v", err)
		}
		if !s.IsClosed() || m.Session(0x0303) != nil {
			t.Fatal("session still registered")
		}
		if _, err := m.Initiate(s, 0, Options{}); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("Initiate on closed = %v", err)
		}
		m.CloseSession(context.Background(), s) // idempotent
		conn.none(t)
	})
}

// TestSessionIDAllocation: ids cycle from a cursor, skip ids in use, and
// when all are taken the least recently used session is closed and its
// id reused (SessionManager.ts:607-660).
func TestSessionIDAllocation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, clk := newTestManager(t, Config{Version: versiontest.Profile()})
		m.sessionIDLimit = 3
		m.nextSessionID = 2
		ctx := context.Background()
		got := make([]uint16, 0, 3)
		for range 3 {
			id, err := m.AllocateSessionID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, uint16(id))
			newSecurePair(t, m, uint16(id), false)
			clk.Advance(time.Second)
		}
		if got[0] != 2 || got[1] != 3 || got[2] != 1 {
			t.Fatalf("ids %v, want [2 3 1]", got)
		}
		// Every id is taken; session 2 has the oldest traffic.
		id, err := m.AllocateSessionID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if id != 2 || m.Session(2) != nil {
			t.Fatalf("reused id %d (session 2 still open: %v), want 2", id, m.Session(2) != nil)
		}
		if conn.count() != 1 {
			t.Fatalf("%d datagrams, want the CloseSession of the evicted session", conn.count())
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: 1, Route: peerAddr}); err == nil {
			t.Fatal("a taken id was registered twice")
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: 0, Route: peerAddr}); err == nil {
			t.Fatal("session id 0 accepted")
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: 9}); err == nil {
			t.Fatal("nil address accepted")
		}
	})
}

// TestUnsecuredSessionParameters: SetTimingParameters replaces the
// intervals with the fallback for each one not stated
// (Session.ts:261-266); the session's parameters start from what the
// discovery knew.
func TestUnsecuredSessionParameters(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, err := m.NewUnsecuredSession(peerAddr, &sessionparams.Parameters{SessionIdleInterval: 900, DataModelRevision: 19})
		if err != nil {
			t.Fatal(err)
		}
		if p := s.Parameters(); p.SessionIdleInterval != 900 || p.SessionActiveInterval != 300 || p.DataModelRevision != 19 {
			t.Fatalf("parameters %+v", p)
		}
		s.SetTimingParameters(sessionparams.Parameters{SessionActiveInterval: 50})
		if p := s.Parameters(); p.SessionIdleInterval != 500 || p.SessionActiveInterval != 50 || p.SessionActiveThreshold != 4000 || p.DataModelRevision != 19 {
			t.Fatalf("after SetTimingParameters %+v", p)
		}
		if s.IsSecure() || s.PeerNodeID() != 0 || s.NodeID() == 0 || s.CaseAuthenticatedTags() != nil || len(s.AttestationChallenge()) != 0 {
			t.Fatal("unsecured session accessors")
		}
		if _, err := m.NewUnsecuredSession(route.Route{}, nil); !errors.Is(err, ErrUnboundRoute) {
			t.Fatal("the zero route accepted")
		}
		_ = m.Close(context.Background())
		if !s.IsClosed() {
			t.Fatal("Manager.Close left the session open")
		}
		if _, err := m.NewUnsecuredSession(peerAddr, nil); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("NewUnsecuredSession after Close = %v", err)
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: 5, Route: peerAddr, Channel: newSecureConfig()}); !errors.Is(err, ErrSessionClosed) {
			t.Fatalf("NewSecureSession after Close = %v", err)
		}
		if _, err := NewManager(nil, Config{Version: versiontest.Profile()}); err == nil {
			t.Fatal("nil Conn accepted")
		}
	})
}

// TestDefaultsAndAccessors: the system clock and math/rand defaults, the
// local parameters, and the reported parameters a secure session keeps.
func TestDefaultsAndAccessors(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, err := NewManager(newFakeConn(), Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Close(context.Background()) }()
		if m.LocalParameters() != DefaultLocalParameters(versiontest.Profile()) {
			t.Fatalf("LocalParameters = %+v", m.LocalParameters())
		}
		fired := make(chan struct{})
		if (clock.System{}).Now().IsZero() {
			t.Fatal("SystemClock.Now is zero")
		}
		clock.System{}.AfterFunc(time.Millisecond, func() { close(fired) })
		<-fired
		own := sessionparams.Parameters{SessionIdleInterval: 1000}
		own.DataModelRevision, own.InteractionModelRevision, own.SpecificationVersion = 1, 1, 1
		custom, err := NewManager(newFakeConn(), Config{Version: versiontest.Profile(), LocalParameters: &own})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = custom.Close(context.Background()) }()
		// The revisions are the version's, whatever the parameters hold.
		if custom.LocalParameters() != stateVersion(own, versiontest.Profile()) {
			t.Fatalf("LocalParameters = %+v", custom.LocalParameters())
		}
		reported := sessionparams.Parameters{MaxPathsPerInvoke: 4}
		s, err := m.NewSecureSession(SecureSessionConfig{
			ID: 7, Route: peerAddr, Channel: newSecureConfig(), PeerParameters: PeerParameters(&reported),
			ReportedParameters: &reported, CaseAuthenticatedTags: []uint32{0x0001_0001}, AttestationChallenge: []byte{1, 2}, Resumed: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if r := s.ReportedParameters(); r == nil || *r != reported || s.Parameters().MaxPathsPerInvoke != 4 ||
			len(s.CaseAuthenticatedTags()) != 1 || len(s.AttestationChallenge()) != 2 || !s.Resumed() {
			t.Fatalf("secure session accessors: %+v", s)
		}
		if _, err := m.NewSecureSession(SecureSessionConfig{ID: 8, Route: peerAddr}); err == nil {
			t.Fatal("a session without keys was accepted")
		}
	})
}

// TestExchangeQueueIsBounded: an exchange whose reader does not call Next
// queues at most [maxQueuedMessages] of the peer's messages; the next one
// aborts the exchange with a flow error, and the delivered-work count
// returns to zero. The module's own bound, ahead of matter.js, whose
// queue has none.
func TestExchangeQueueIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0303, false)
		x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		done := sendAsync(x, im.OpcodeReadRequest, []byte{7}, SendOptions{})
		out := p.decode(t, conn.nextOn(t, x).bytes)
		reply := message.ProtocolHeader{NeedsAck: true, HasAck: true, AckCounter: out.hdr.MessageCounter, Opcode: im.OpcodeReportData, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID}
		m.HandleMessage(p.send(t, 0x0303, reply, []byte{8}), peerAddr)
		if err := waitErr(t, done); err != nil {
			t.Fatal(err)
		}
		more := message.ProtocolHeader{NeedsAck: true, Opcode: im.OpcodeReportData, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID}
		for range maxQueuedMessages - 1 {
			m.HandleMessage(p.send(t, 0x0303, more, []byte{9}), peerAddr)
		}
		synctest.Wait()
		if x.considerClosed() {
			t.Fatalf("closed at %d queued messages", maxQueuedMessages)
		}
		m.HandleMessage(p.send(t, 0x0303, more, []byte{10}), peerAddr)
		synctest.Wait()
		select {
		case <-x.Done():
		default:
			t.Fatalf("still open past %d queued messages", maxQueuedMessages)
		}
		if _, err := x.Next(context.Background(), ReceiveOptions{}); !errors.Is(err, ErrFlow) {
			t.Fatalf("Next after the overflow: %v, want a flow error", err)
		}
		if n := m.inflight.Snapshot()[inflight.ExchangeDelivered]; n != 0 {
			t.Fatalf("%d delivered messages still counted", n)
		}
	})
}
