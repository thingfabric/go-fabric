// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package exchange

import (
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// eventLog collects observed messages.
type eventLog struct {
	mu  sync.Mutex
	evs []exchangeseam.MessageEvent
}

func (l *eventLog) add(ev exchangeseam.MessageEvent) {
	l.mu.Lock()
	l.evs = append(l.evs, ev)
	l.mu.Unlock()
}

func (l *eventLog) all() []exchangeseam.MessageEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]exchangeseam.MessageEvent(nil), l.evs...)
}

// TestMessageObserver (exchangeseam.ObserveMessages): an observer sees a
// sent message, its retransmission, the standalone ack the manager sends
// and every received message at header level — an Interaction Model
// StatusResponse's status and a Secure Channel StatusReport's codes
// decoded — and nothing once stopped.
func TestMessageObserver(t *testing.T) {
	t.Parallel()
	m, conn, clock := newTestManager(t, Config{Version: versiontest.Profile()})
	s, p := newSecurePair(t, m, 0x0301, false)
	if m.observing() {
		t.Fatal("observing without an observer")
	}
	m.observeMessages(nil)() // a nil observer registers nothing
	var l eventLog
	stop := m.observeMessages(l.add)
	if !m.observing() {
		t.Fatal("not observing")
	}
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
	first := p.decode(t, conn.nextOn(t, x).bytes)
	iv, active := s.timing()
	clock.Advance(RetransmissionInterval(0, iv, active, 0.5, Pad{}))
	conn.next(t)
	p.send(t, s.ID(), message.ProtocolHeader{
		HasAck: true, AckCounter: first.hdr.MessageCounter, NeedsAck: true,
		Opcode: 0x01, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID,
	}, []byte{0x15, 0x24, 0x00, 0x80, 0x18})
	if err := waitErr(t, done); err != nil {
		t.Fatal(err)
	}
	report := mrp.StatusReport{General: 1, ProtocolID: mrp.SecureChannelProtocolID, Protocol: 4}.Encode()
	p.send(t, s.ID(), message.ProtocolHeader{
		Opcode: uint8(mrp.SCOpcodeStatusReport), ExchangeID: x.ID() + 7, ProtocolID: mrp.SecureChannelProtocolID,
	}, report)
	clock.Advance(time.Second) // the standalone ack of the StatusResponse

	var sent, retransmitted, imStatus, scStatus, ack bool
	for _, ev := range l.all() {
		switch {
		case ev.Outbound && ev.Opcode == im.OpcodeReadRequest && ev.Retransmission == 0:
			sent = ev.Secure && ev.SessionID == uint16(s.ID()) && ev.NeedsAck && ev.IMStatus == -1
		case ev.Outbound && ev.Opcode == im.OpcodeReadRequest:
			retransmitted = ev.Retransmission == 1
		case !ev.Outbound && ev.ProtocolID == im.InteractionModelProtocolID:
			imStatus = ev.IMStatus == 0x80 && ev.HasAck && ev.AckCounter == uint32(first.hdr.MessageCounter)
		case !ev.Outbound && ev.HasStatus:
			scStatus = ev.General == 1 && ev.StatusCode == 4
		case ev.Outbound && ev.Opcode == uint8(mrp.StandaloneAckOpcode):
			ack = true
		}
	}
	if !sent || !retransmitted || !imStatus || !scStatus || !ack {
		t.Fatalf("sent %v, retransmitted %v, IM status %v, SC status %v, ack %v: %+v", sent, retransmitted, imStatus, scStatus, ack, l.all())
	}
	stop()
	stop()
	n := len(l.all())
	if m.observing() {
		t.Fatal("observing after stop")
	}
	y, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	_ = sendAsync(y, im.OpcodeReadRequest, nil, SendOptions{})
	conn.nextOn(t, y)
	if len(l.all()) != n {
		t.Fatal("an event after stop")
	}
}
