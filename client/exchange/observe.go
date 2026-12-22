// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// messageObservers are the functions [exchangeseam.ObserveMessages]
// registered: copy on write, so the send and receive paths read them
// without a lock.
type messageObservers struct {
	mu   sync.Mutex
	list atomic.Pointer[[]*func(exchangeseam.MessageEvent)]
}

// observeMessages registers fn (exchangeseam.ObserveMessages).
func (m *Manager) observeMessages(fn func(exchangeseam.MessageEvent)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	entry := &fn
	o := &m.observers
	o.mu.Lock()
	var next []*func(exchangeseam.MessageEvent)
	if cur := o.list.Load(); cur != nil {
		next = slices.Clone(*cur)
	}
	next = append(next, entry)
	o.list.Store(&next)
	o.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			o.mu.Lock()
			defer o.mu.Unlock()
			cur := o.list.Load()
			if cur == nil {
				return
			}
			next := slices.DeleteFunc(slices.Clone(*cur), func(e *func(exchangeseam.MessageEvent)) bool { return e == entry })
			o.list.Store(&next)
		})
	}
}

// observing reports whether a message observer is registered.
func (m *Manager) observing() bool {
	l := m.observers.list.Load()
	return l != nil && len(*l) > 0
}

// emitMessage hands ev to every observer.
func (m *Manager) emitMessage(ev exchangeseam.MessageEvent) {
	l := m.observers.list.Load()
	if l == nil {
		return
	}
	for _, fn := range *l {
		(*fn)(ev)
	}
}

// messageEvent is the header-level event of a message on s: proto's
// header, its counter, its payload's size and decoded status.
func (m *Manager) messageEvent(s *Session, outbound bool, proto message.ProtocolHeader, counter datatype.MessageCounter, payload []byte) exchangeseam.MessageEvent {
	r := s.Route()
	ev := exchangeseam.MessageEvent{
		At: m.clock.Now(), Outbound: outbound, Secure: s.IsSecure(), SessionID: uint16(s.ID()),
		Peer: r.String(), PeerAddr: r.AddrPort(),
		ExchangeID: uint16(proto.ExchangeID), Initiator: proto.Initiator, ProtocolID: proto.ProtocolID, Opcode: proto.Opcode,
		Counter: uint32(counter), NeedsAck: proto.NeedsAck, HasAck: proto.HasAck, AckCounter: uint32(proto.AckCounter),
		Size: len(payload), IMStatus: -1,
	}
	if ev.Secure {
		ev.FabricIndex, ev.PeerNodeID = uint8(s.FabricIndex()), uint64(s.PeerNodeID())
	}
	decodeStatus(&ev, payload)
	return ev
}

// inboundEvent is the event of msg received on s.
func (m *Manager) inboundEvent(s *Session, msg *Message, duplicate bool) exchangeseam.MessageEvent {
	proto := message.ProtocolHeader{
		Initiator: msg.Initiator, NeedsAck: msg.RequiresAck, Opcode: msg.Opcode, ExchangeID: msg.ExchangeID,
		ProtocolID: msg.ProtocolID, HasAck: msg.HasAck, AckCounter: msg.AckCounter,
	}
	ev := m.messageEvent(s, false, proto, msg.Counter, msg.Payload)
	ev.Duplicate = duplicate
	return ev
}

// decodeStatus fills ev's status from payload: a Secure Channel
// StatusReport's three fields, or an Interaction Model StatusResponse's
// status — the anonymous structure whose first element is the one-byte
// context tag 0 (0x15 0x24 0x00 status).
func decodeStatus(ev *exchangeseam.MessageEvent, payload []byte) {
	switch {
	case ev.ProtocolID == mrp.SecureChannelProtocolID && mrp.SCOpcode(ev.Opcode) == mrp.SCOpcodeStatusReport:
		if r, ok := mrp.DecodeStatusReport(payload); ok {
			ev.HasStatus = true
			ev.General = uint16(r.General)
			ev.StatusProtocol = uint32(r.VendorID)<<16 | uint32(r.ProtocolID)
			ev.StatusCode = r.Protocol
		}
	case ev.ProtocolID == imProtocol && ev.Opcode == imStatusResponse:
		if len(payload) >= 4 && payload[0] == 0x15 && payload[1] == 0x24 && payload[2] == 0x00 {
			ev.IMStatus = int(payload[3])
		}
	}
}

// The Interaction Model's protocol id and its StatusResponse opcode.
const (
	imProtocol       = 0x0001
	imStatusResponse = 0x01
)
