// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// TestAddressOverrideAndSetRoute: an exchange with an address override
// sends — first transmission and retransmissions — to the override while
// the session and its other exchanges keep the session's address
// (addressOverride, MessageExchange.ts:828-831 and
// MessageExchange.ts:1027); SetRoute moves every later send
// (session.channel.networkAddress = address, PeerAddressMonitor.ts:243).
func TestAddressOverrideAndSetRoute(t *testing.T) {
	t.Parallel()
	m, conn, clock := newTestManager(t, Config{Version: versiontest.Profile()})
	s, p := newSecurePair(t, m, 0x0321, false)
	other := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::2"), Port: 5540})
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{AddressOverride: other})
	done := sendAsync(x, im.OpcodeReadRequest, nil, SendOptions{})
	d := conn.nextOn(t, x)
	if d.to != other {
		t.Fatalf("override send went to %v", d.to)
	}
	first := p.decode(t, d.bytes)
	iv, active := s.timing()
	clock.Advance(RetransmissionInterval(0, iv, active, 0.5, Pad{}))
	if d := conn.next(t); d.to != other {
		t.Fatalf("override retransmission went to %v", d.to)
	}
	p.send(t, s.ID(), ackFor(x.ID(), first.hdr.MessageCounter), nil)
	if err := waitErr(t, done); err != nil {
		t.Fatal(err)
	}
	if s.Route() != peerAddr {
		t.Fatalf("the override moved the session to %v", s.Route())
	}
	y, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	if err := y.Send(context.Background(), im.OpcodeReadRequest, nil, SendOptions{DisableMRP: true}); err != nil {
		t.Fatal(err)
	}
	if d := conn.next(t); d.to != peerAddr {
		t.Fatalf("plain exchange sent to %v", d.to)
	}
	s.SetRoute(other)
	s.SetRoute(route.Route{})
	if err := y.Send(context.Background(), im.OpcodeReadRequest, nil, SendOptions{DisableMRP: true}); err != nil {
		t.Fatal(err)
	}
	if d := conn.next(t); d.to != other || s.Route() != other {
		t.Fatalf("after SetRoute the send went to %v, session at %v", d.to, s.Route())
	}
}

// TestActiveTimestamp: a secure session starts active at creation
// (setActiveTimestamp: true, NodeSession.ts:137); a receipt moves the
// stamp (notifyActivity, Session.ts:142-148); the unsecured session is
// zero until the peer's first message.
func TestActiveTimestamp(t *testing.T) {
	t.Parallel()
	m, _, clock := newTestManager(t, Config{Version: versiontest.Profile()})
	s, p := newSecurePair(t, m, 0x0322, false)
	created := s.ActiveTimestamp()
	if created.IsZero() {
		t.Fatal("secure session without an active timestamp")
	}
	clock.Advance(time.Minute)
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	p.send(t, s.ID(), message.ProtocolHeader{Opcode: im.OpcodeReportData, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID}, nil)
	if got := s.ActiveTimestamp(); !got.Equal(created.Add(time.Minute)) {
		t.Fatalf("active timestamp %v, want %v", got, created.Add(time.Minute))
	}
	u, up := newUnsecured(t, m)
	if !u.ActiveTimestamp().IsZero() {
		t.Fatal("unsecured session active before any receipt")
	}
	up.reply(0x4242, 0, 0x40, false, nil, nil)
	if u.ActiveTimestamp().IsZero() {
		t.Fatal("receipt did not stamp the unsecured session")
	}
}

// TestNewExchangeMovesSessionToSource: a message that opens a new exchange
// on a secure session from another address moves the session there — the
// report is acked at the new address and the observer learns of it; a
// message inside an existing exchange moves nothing. Mirrors matter.js
// fromInitialMessage and the channel.socket after it,
// ExchangeManager.ts:472-480.
func TestNewExchangeMovesSessionToSource(t *testing.T) {
	t.Parallel()
	m, conn, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	s, p := newSecurePair(t, m, 0x0323, false)
	moved := make(chan route.Route, 4)
	s.OnRouteChanged(func(a route.Route) { moved <- a })
	h, calls := recordingHandler(nil)
	m.SetProtocolHandler(im.InteractionModelProtocolID, h)
	other := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::7"), Port: 5540})

	// Inside an existing exchange: no move.
	x, _ := m.Initiate(s, im.InteractionModelProtocolID, Options{})
	p.sendFrom(t, other, s.ID(), message.ProtocolHeader{Opcode: im.OpcodeReportData, ExchangeID: x.ID(), ProtocolID: im.InteractionModelProtocolID}, nil)
	if s.Route() != peerAddr {
		t.Fatalf("a message inside an existing exchange moved the session to %v", s.Route())
	}

	p.sendFrom(t, other, s.ID(), peerOpens(0x6101, im.InteractionModelProtocolID, im.OpcodeReportData, true), []byte{0x15, 0x18})
	waitHandled(t, calls)
	if got := s.Route(); got != other {
		t.Fatalf("session at %v, want %v", got, other)
	}
	select {
	case a := <-moved:
		if a != other {
			t.Fatalf("observer told %v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("observer not told of the move")
	}
	d := conn.next(t)
	if ack := p.decode(t, d.bytes); mrp.SCOpcode(ack.proto.Opcode) != mrp.StandaloneAckOpcode || ack.proto.ExchangeID != 0x6101 {
		t.Fatalf("ack %+v", ack.proto)
	}
	if d.to != other {
		t.Fatalf("ack went to %v, want the new address %v", d.to, other)
	}
}

// TestAddressHelpers: satAdd saturates at both Duration bounds; the
// route observer can be removed; routes compare the zone; an unsecured
// session moves nothing.
func TestAddressHelpers(t *testing.T) {
	t.Parallel()
	if satAdd(math.MaxInt64, time.Second) != math.MaxInt64 || satAdd(math.MinInt64, -time.Second) != math.MinInt64 || satAdd(time.Second, time.Second) != 2*time.Second {
		t.Fatal("satAdd")
	}
	a := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540, Zone: "eth0"})
	if a == (route.Route{}) || a == route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540, Zone: "eth1"}) {
		t.Fatal("route equality ignores the zone")
	}
	m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	s, _ := newSecurePair(t, m, 0x0324, false)
	called := false
	stop := s.OnRouteChanged(func(route.Route) { called = true })
	stop()
	s.SetRoute(a)
	if called || s.Route() != a {
		t.Fatal("a removed observer was called, or SetRoute did not move")
	}
	u, _ := newUnsecured(t, m)
	before := u.Route()
	u.adoptSource(route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::5"), Port: 5540}))
	if u.Route() != before {
		t.Fatal("an unsecured session moved")
	}
}

// TestRouteChangedReachesEveryObserver: a second observer beside the
// peer's gets every move, in registration order, and a panicking one
// keeps neither the move nor the others from happening.
func TestRouteChangedReachesEveryObserver(t *testing.T) {
	t.Parallel()
	m, _, _ := newTestManager(t, Config{Version: versiontest.Profile()})
	s, _ := newSecurePair(t, m, 0x0325, false)
	var got []string
	s.OnRouteChanged(func(route.Route) { got = append(got, "peer") })
	s.OnRouteChanged(func(route.Route) { panic("host") })
	stop := s.OnRouteChanged(func(route.Route) { got = append(got, "host") })
	a := route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::9"), Port: 5540})
	s.SetRoute(a)
	if s.Route() != a || len(got) != 2 || got[0] != "peer" || got[1] != "host" {
		t.Fatalf("route %v, observers %v", s.Route(), got)
	}
	stop()
	stop()
	s.SetRoute(route.FromUDPAddr(&net.UDPAddr{IP: net.ParseIP("fd00::a"), Port: 5540}))
	if len(got) != 3 || got[2] != "peer" {
		t.Fatalf("after stop: %v", got)
	}
}
