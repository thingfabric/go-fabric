// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// handled is one call of a test ProtocolHandler.
type handled struct {
	x     *Exchange
	first *Message
}

// recordingHandler returns a handler that reports each call on the
// channel and then waits for release.
func recordingHandler(release <-chan struct{}) (h ProtocolHandler, calls <-chan handled) {
	ch := make(chan handled, 8)
	return func(x *Exchange, first *Message) {
		ch <- handled{x: x, first: first}
		if release != nil {
			<-release
		}
	}, ch
}

func waitHandled(t *testing.T, ch <-chan handled) handled {
	t.Helper()
	select {
	case h := <-ch:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("handler not called")
		return handled{}
	}
}

// TestHandlerTakesPeerOpenedIMExchange: a handler for the IM protocol
// receives the first message of an exchange the peer opens on a secure
// session (onNewExchange, ExchangeManager.ts:456-486); the message is not
// queued again for Next; the receive path does not wait for the handler —
// a second exchange reaches it while the first is still running; when the
// handler returns the exchange closes and the owed ack goes out at once.
func TestHandlerTakesPeerOpenedIMExchange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0401, false)
		release := make(chan struct{})
		h, calls := recordingHandler(release)
		m.SetProtocolHandler(im.InteractionModelProtocolID, h)

		p.send(t, s.ID(), peerOpens(0x6001, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
		first := waitHandled(t, calls)
		if first.first.Opcode != im.OpcodeReportData || first.x.Session() != s || first.x.ID() != 0x6001 {
			t.Fatalf("handler got %+v on exchange %d", first.first, first.x.ID())
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		if msg, err := first.x.Next(ctx, ReceiveOptions{Timeout: time.Hour}); err == nil {
			t.Fatalf("Next returned the first message again: %+v", msg)
		}
		cancel()
		// The receive path is free: a second exchange is dispatched while the
		// first handler blocks.
		p.send(t, s.ID(), peerOpens(0x6002, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
		second := waitHandled(t, calls)
		if second.x.ID() != 0x6002 {
			t.Fatalf("second handler on exchange %d", second.x.ID())
		}
		close(release)
		for range 2 {
			ack := p.decode(t, conn.next(t).bytes)
			if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.Initiator || !ack.proto.HasAck {
				t.Fatalf("ack %+v", ack.proto)
			}
		}
		for _, x := range []*Exchange{first.x, second.x} {
			select {
			case <-x.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("exchange not closed after its handler returned")
			}
		}
		// Removing the handler: the next message is acknowledged and dropped.
		m.SetProtocolHandler(im.InteractionModelProtocolID, nil)
		p.send(t, s.ID(), peerOpens(0x6003, im.InteractionModelProtocolID, im.OpcodeReportData, true), nil)
		if ack := p.decode(t, conn.next(t).bytes); mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.ExchangeID != 0x6003 {
			t.Fatalf("ack %+v", ack.proto)
		}
		select {
		case h := <-calls:
			t.Fatalf("removed handler called for exchange %d", h.x.ID())
		default:
		}
	})
}

// TestHandlerNotForUnsecuredOrSecureChannel: an IM handler is not
// consulted on an unsecured session; a Secure Channel handler is not
// consulted on a secure session (the built-in one stays).
func TestHandlerNotForUnsecuredOrSecureChannel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0402, false)
		h, calls := recordingHandler(nil)
		m.SetProtocolHandler(im.InteractionModelProtocolID, h)
		m.SetProtocolHandler(mrp.SecureChannelProtocolID, h)
		p.send(t, s.ID(), peerOpens(0x6004, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), true), nil)
		if ack := p.decode(t, conn.next(t).bytes); mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode {
			t.Fatalf("ack %+v", ack.proto)
		}
		unsecuredRequest(m, 0x7777, 1, 0x6005, im.InteractionModelProtocolID, im.OpcodeReportData, nil)
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.hdr.DestNodeID != 0x7777 {
			t.Fatalf("unsecured ack %+v / %+v", ack.hdr, ack.proto)
		}
		select {
		case c := <-calls:
			t.Fatalf("handler called for %+v", c.first)
		case <-time.After(20 * time.Millisecond):
		}
		waitNoInbound(t, m)
	})
}

// unsecuredRequest delivers a peer-initiated unsecured message from source
// node id src.
func unsecuredRequest(m *Manager, src uint64, counter datatype.MessageCounter, xid datatype.ExchangeID, protocol uint16, opcode uint8, payload []byte) {
	hdr := message.Header{MessageCounter: counter, HasSourceNodeID: true, SourceNodeID: src}
	proto := message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: opcode, ExchangeID: xid, ProtocolID: protocol}
	m.HandleMessage(append(append(headerBytes(hdr), headerBytes(proto)...), payload...), peerAddr)
}

// waitNoInbound waits until no inbound session is left: the release runs
// after the datagram's answer went out.
func waitNoInbound(t *testing.T, m *Manager) {
	t.Helper()
	synctest.Wait()
	if n := countInbound(m); n != 0 {
		t.Fatalf("%d inbound sessions left", n)
	}
}

func countInbound(m *Manager) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.unsecured {
		if s.inbound {
			n++
		}
	}
	return n
}

// TestSigma1ReachesHandlerOnInboundSession: a Sigma1 on an unsecured
// session the peer opens reaches the Secure Channel handler
// (ExchangeManager.ts:307-311, :324-327, SecureChannelProtocol.ts:132-134
// at 2fc8945be): the session is keyed by the peer's source node id, our
// messages name it as destination, a retransmitted Sigma1 is acknowledged on
// the same exchange, the peer's next message reaches the handler's Next, and
// the session is closed once the handler is done.
func TestSigma1ReachesHandlerOnInboundSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		got := make(chan handled, 1)
		done := make(chan struct{})
		m.SetProtocolHandler(mrp.SecureChannelProtocolID, func(x *Exchange, first *Message) {
			got <- handled{x: x, first: first}
			<-done
		})
		unsecuredRequest(m, 0x8888, 10, 0x6100, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), []byte{0x15, 0x18})
		h := waitHandled(t, got)
		s := h.x.Session()
		if s.IsSecure() || !s.IsInbound() || s.NodeID() != 0 || mrp.SCOpcode(h.first.Opcode) != mrp.SCOpcodeSigma1 {
			t.Fatalf("session secure %v inbound %v node %X, first %+v", s.IsSecure(), s.IsInbound(), s.NodeID(), h.first)
		}
		// A retransmission of Sigma1 is a duplicate: acknowledged on the
		// exchange, not a second handler call.
		unsecuredRequest(m, 0x8888, 10, 0x6100, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), []byte{0x15, 0x18})
		dup := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(dup.proto.Opcode) != mrp.StandaloneAckOpcode || dup.hdr.DestSize != message.DestNodeID || dup.hdr.DestNodeID != 0x8888 || dup.hdr.HasSourceNodeID {
			t.Fatalf("duplicate ack %+v / %+v", dup.hdr, dup.proto)
		}
		// The handler answers; the reply names the peer as destination and
		// carries the owed ack.
		sendDone := sendAsync(h.x, uint8(mrp.SCOpcodeSigma2), []byte{1}, SendOptions{})
		reply := decodeUnsecured(t, conn.nextOn(t, h.x).bytes)
		if mrp.SCOpcode(reply.proto.Opcode) != mrp.SCOpcodeSigma2 || reply.proto.Initiator || reply.hdr.DestNodeID != 0x8888 || !reply.proto.HasAck || reply.proto.AckCounter != 10 {
			t.Fatalf("reply %+v / %+v", reply.hdr, reply.proto)
		}
		// The peer's Sigma3 acknowledges it and reaches Next.
		hdr := message.Header{MessageCounter: 11, HasSourceNodeID: true, SourceNodeID: 0x8888}
		proto := message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: uint8(mrp.SCOpcodeSigma3), ExchangeID: 0x6100, ProtocolID: mrp.SecureChannelProtocolID, HasAck: true, AckCounter: reply.hdr.MessageCounter}
		m.HandleMessage(append(headerBytes(hdr), headerBytes(proto)...), peerAddr)
		if err := waitErr(t, sendDone); err != nil {
			t.Fatalf("Send: %v", err)
		}
		msg, err := h.x.Next(context.Background(), ReceiveOptions{Timeout: time.Second})
		if err != nil || mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodeSigma3 {
			t.Fatalf("Next = %+v, %v", msg, err)
		}
		close(done)
		// The session closes — Closing fires first, then it leaves the table.
		synctest.Wait()
		if !s.IsClosed() || countInbound(m) != 0 {
			t.Fatalf("inbound session not released after the handler: closed %v, %d left", s.IsClosed(), countInbound(m))
		}
	})
}

// TestSigma1WithoutHandlerIsAcknowledged: without a Secure Channel handler
// a Sigma1 is only acknowledged; an unsecured request without a source
// node id is dropped; no inbound session remains.
func TestSigma1WithoutHandlerIsAcknowledged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		unsecuredRequest(m, 0x9999, 1, 0x6200, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeSigma1), nil)
		ack := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.AckCounter != 1 || ack.hdr.DestNodeID != 0x9999 {
			t.Fatalf("ack %+v / %+v", ack.hdr, ack.proto)
		}
		hdr := message.Header{MessageCounter: 2}
		proto := message.ProtocolHeader{Initiator: true, NeedsAck: true, Opcode: uint8(mrp.SCOpcodeSigma1), ExchangeID: 0x6201}
		m.HandleMessage(append(headerBytes(hdr), headerBytes(proto)...), peerAddr)
		conn.none(t)
		waitNoInbound(t, m)
	})
}

// TestPBKDFParamRequestIsRefused: a PBKDFParamRequest is answered with a
// StatusReport Failure / InvalidParam (SecureChannelProtocol.ts:121-129);
// once acknowledged the exchange and the inbound session close.
func TestPBKDFParamRequestIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		unsecuredRequest(m, 0xAAAA, 5, 0x6300, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodePBKDFParamRequest), []byte{0x15, 0x18})
		d := decodeUnsecured(t, conn.next(t).bytes)
		if mrp.SCOpcode(d.proto.Opcode) != mrp.SCOpcodeStatusReport || d.hdr.DestNodeID != 0xAAAA || !d.proto.HasAck || d.proto.AckCounter != 5 || !d.proto.NeedsAck {
			t.Fatalf("refusal %+v / %+v", d.hdr, d.proto)
		}
		r, ok := mrp.DecodeStatusReport(d.payload)
		if !ok || r.General != mrp.GeneralStatusFailure || mrp.SecureChannelStatusCode(r.Protocol) != mrp.SecureChannelStatusInvalidParam {
			t.Fatalf("status %+v", r)
		}
		hdr := message.Header{MessageCounter: 6, HasSourceNodeID: true, SourceNodeID: 0xAAAA}
		proto := message.ProtocolHeader{Initiator: true, Opcode: uint8(mrp.StandaloneAckOpcode), ExchangeID: 0x6300, ProtocolID: mrp.SecureChannelProtocolID, HasAck: true, AckCounter: d.hdr.MessageCounter}
		m.HandleMessage(append(headerBytes(hdr), headerBytes(proto)...), peerAddr)
		synctest.Wait()
		if countInbound(m) != 0 {
			t.Fatal("inbound session left after the refusal")
		}
	})
}

// TestPeerOpenedExchangeOnClosingSessionDeclined: a session that is lost
// declines a new exchange (ExchangeManager.ts:435-438 at 2fc8945be) — no handler call,
// no ack.
//
// handlePeerLoss marks the session closing while an exchange of ours is
// still open, so it stays registered and the datagram reaches route. With
// peerLost alone the session is not closing, and its handler would
// acknowledge on a goroutine; synctest.Wait lets such a goroutine run
// before the assertions.
func TestPeerOpenedExchangeOnClosingSessionDeclined(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0403, false)
		h, calls := recordingHandler(nil)
		m.SetProtocolHandler(im.InteractionModelProtocolID, h)
		ours, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		b := func() []byte {
			hdr := message.Header{SessionID: s.ID()}
			sealed, err := p.ch.Encrypt(&hdr, append(headerBytes(peerOpens(0x6400, im.InteractionModelProtocolID, im.OpcodeReportData, true)), 0x15, 0x18))
			if err != nil {
				t.Fatal(err)
			}
			return append(headerBytes(hdr), sealed...)
		}()
		s.handlePeerLoss(errors.New("peer gone"), ours)
		if !s.IsPeerLost() || !s.IsClosing() || s.IsClosed() {
			t.Fatalf("lost %v closing %v closed %v, want lost and closing, not closed", s.IsPeerLost(), s.IsClosing(), s.IsClosed())
		}
		m.HandleMessage(b, peerAddr)
		synctest.Wait()
		conn.none(t)
		select {
		case c := <-calls:
			t.Fatalf("handler called on a lost session: %+v", c.first)
		default:
		}
		ours.Close()
	})
}

// TestCloseWaitsForTheHandlers pins the manager as the owner of its
// handler goroutines (ADR 0026 principle 5): Close returns only after a
// running handler did, is bounded by its context while one still runs, and
// a closed manager starts no handler for a message that arrives later.
func TestCloseWaitsForTheHandlers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0401, false)
		release := make(chan struct{})
		h, calls := recordingHandler(release)
		var returned atomic.Bool
		m.SetProtocolHandler(im.InteractionModelProtocolID, func(x *Exchange, first *Message) {
			h(x, first)
			returned.Store(true)
		})
		p.send(t, s.ID(), peerOpens(0x6001, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
		waitHandled(t, calls)

		// The handler blocks (host code that does not watch its exchange):
		// a bounded Close reports it.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := m.Close(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Close with a handler running = %v, want context.Canceled", err)
		}
		close(release)
		if err := m.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if !returned.Load() {
			t.Fatal("Close returned before the handler did")
		}
		// Closed: a message for a new exchange starts no handler.
		p.send(t, s.ID(), peerOpens(0x6002, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
		select {
		case got := <-calls:
			t.Fatalf("a closed manager ran a handler for exchange %d", got.x.ID())
		default:
		}
	})
}

// TestVendorProtocolIsNoCommonOne: a message of a vendor's protocol whose 16
// bits are those of the Interaction Model or the Secure Channel reaches no
// handler; it is acknowledged when it asks for it and dropped. On an exchange
// of the Interaction Model it is dropped too. Mirrors matter.js
// packages/protocol/src/codec/MessageCodec.ts:468-469 at 2fc8945be (the
// vendor id is part of the protocol id the handlers are kept by).
func TestVendorProtocolIsNoCommonOne(t *testing.T) {
	t.Parallel()
	vendor := func(p message.ProtocolHeader) message.ProtocolHeader {
		p.HasVendorID, p.VendorID = true, 0xFFF1
		return p
	}
	synctest.Test(t, func(t *testing.T) {
		m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0402, false)
		h, calls := recordingHandler(nil)
		m.SetProtocolHandler(im.InteractionModelProtocolID, h)

		p.send(t, s.ID(), vendor(peerOpens(0x6101, im.InteractionModelProtocolID, im.OpcodeInvokeRequest, true)), []byte{0x15, 0x18})
		p.send(t, s.ID(), vendor(peerOpens(0x6102, mrp.SecureChannelProtocolID, uint8(mrp.SCOpcodeStatusReport), true)), statusBody(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusCloseSession))
		synctest.Wait()
		if len(calls) != 0 {
			t.Error("the handler of the common protocol got a vendor's message")
		}
		if s.IsClosed() || s.IsClosing() {
			t.Error("a vendor's message closed the session")
		}
		for _, id := range []datatype.ExchangeID{0x6101, 0x6102} {
			if d := p.decode(t, conn.next(t).bytes); d.proto.ExchangeID != id || d.proto.Opcode != uint8(mrp.StandaloneAckOpcode) || !d.proto.HasAck {
				t.Errorf("answered %+v, want exchange %#x acknowledged", d.proto, id)
			}
		}

		x, err := m.Initiate(s, im.InteractionModelProtocolID, Options{})
		if err != nil {
			t.Fatal(err)
		}
		p.send(t, s.ID(), vendor(message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeReportData, ExchangeID: x.ID()}), []byte{0x15, 0x18})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if msg, err := x.Next(ctx, ReceiveOptions{Timeout: time.Hour}); err == nil {
			t.Errorf("the exchange took a vendor's message: %+v", msg)
		}
	})
}

// TestHandlerPanicEndsItsExchangeOnly: a handler that panics ends its
// exchange as one that returns does, and the session serves the next.
func TestHandlerPanicEndsItsExchangeOnly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
		s, p := newSecurePair(t, m, 0x0401, false)
		calls := make(chan *Exchange, 2)
		m.SetProtocolHandler(im.InteractionModelProtocolID, func(x *Exchange, _ *Message) {
			calls <- x
			if x.ID() == 0x6001 {
				panic("handler")
			}
		})
		for _, id := range []datatype.ExchangeID{0x6001, 0x6002} {
			p.send(t, s.ID(), peerOpens(id, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
			x := <-calls
			if x.ID() != id {
				t.Fatalf("handler on exchange %#x, want %#x", x.ID(), id)
			}
			<-x.Done()
		}
	})
}
