// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
)

// fakeClock is the test clock, a [clocktest.Fake]: timers fire, in order,
// inside Advance.
type fakeClock struct{ *clocktest.Fake }

func newFakeClock() *fakeClock { return &fakeClock{clocktest.New(time.Unix(3_000_000, 0))} }

// pending lists the time left on each armed timer.
func (c *fakeClock) pending() []time.Duration { return c.Armed() }

// waitTimer lets the case's synctest bubble settle and fails unless a
// timer of duration d is armed: once every goroutine of the bubble is
// durably blocked, the subject has armed what it will arm until the test
// moves the fake. It must run inside synctest.Test.
func (c *fakeClock) waitTimer(t *testing.T, d time.Duration) {
	t.Helper()
	synctest.Wait()
	if !slices.Contains(c.pending(), d) {
		t.Fatalf("no timer of %v armed (pending %v)", d, c.pending())
	}
}

// fakeConn records the datagrams the manager sends, and where to: the
// address each went to by its message counter, and every destination in
// order.
type fakeConn struct {
	ch   chan []byte
	mu   sync.Mutex
	to   map[uint32]*net.UDPAddr
	dsts []*net.UDPAddr
	// fail, when set, fails every send with errSocket and records nothing.
	fail bool
}

// errSocket is the failure of a fakeConn set to fail.
var errSocket = errors.New("socket failed")

func (c *fakeConn) Send(to *net.UDPAddr, payload []byte) error {
	c.mu.Lock()
	if c.fail {
		c.mu.Unlock()
		return errSocket
	}
	c.dsts = append(c.dsts, to)
	if hdr, _, err := message.UnmarshalHeader(payload); err == nil {
		if c.to == nil {
			c.to = map[uint32]*net.UDPAddr{}
		}
		c.to[uint32(hdr.MessageCounter)] = to
	}
	c.mu.Unlock()
	c.ch <- append([]byte(nil), payload...)
	return nil
}

// dest is the address the datagram with message counter n went to.
func (c *fakeConn) dest(n uint32) *net.UDPAddr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.to[n]
}

// destinations are the addresses of the datagrams sent so far, in order.
func (c *fakeConn) destinations() []*net.UDPAddr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.dsts)
}

var peerAddr = &net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540}

// scripted is a manager with one secure session and its peer.
type scripted struct {
	mgr     *exchange.Manager
	clock   *fakeClock
	conn    *fakeConn
	session *exchange.Session
	peer    *channel.Session
	counter datatype.MessageCounter
	// sent is the counter the last message of the peer went out with.
	sent datatype.MessageCounter
}

func newScripted(t *testing.T) *scripted {
	t.Helper()
	return newScriptedWith(t, nil)
}

// newScriptedWith is newScripted with the session parameters the peer
// reported (nil reported nothing).
func newScriptedWith(t *testing.T, reported *sessionparams.Parameters) *scripted {
	t.Helper()
	return newScriptedOn(t, reported, 1)
}

// newScriptedOn is newScriptedWith on a session of fabricIndex — 0 for a
// session that is not CASE, as a PASE session with a commissionee is.
func newScriptedOn(t *testing.T, reported *sessionparams.Parameters, fabricIndex datatype.FabricIndex) *scripted {
	t.Helper()
	return newScriptedFor(t, reported, fabricIndex, 0x2222)
}

// newScriptedFor is newScriptedOn with the session's peer node id stated:
// 0 for a session that names no peer node.
func newScriptedFor(t *testing.T, reported *sessionparams.Parameters, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) *scripted {
	t.Helper()
	return newScriptedTraced(t, reported, fabricIndex, peerNodeID, nil)
}

// newScriptedTraced is newScriptedFor with the manager's tracer.
func newScriptedTraced(t *testing.T, reported *sessionparams.Parameters, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, tracer contract.Tracer) *scripted {
	t.Helper()
	conn := &fakeConn{ch: make(chan []byte, 1024)}
	clock := newFakeClock()
	m, err := exchange.NewManager(conn, exchange.Config{Version: versiontest.Profile(), Clock: clock, Rand: func() float64 { return 0.5 }, Tracer: tracer})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	i2r, r2i := bytes.Repeat([]byte{0x11}, 16), bytes.Repeat([]byte{0x22}, 16)
	s, err := m.NewSecureSession(exchange.SecureSessionConfig{
		ID: 0x0101, Route: route.FromUDPAddr(peerAddr), FabricIndex: fabricIndex,
		Channel:        channel.Config{EncryptKey: i2r, DecryptKey: r2i, LocalNodeID: 0x1111, PeerNodeID: peerNodeID, PeerSessionID: 0x7101},
		PeerParameters: exchange.PeerParameters(reported),
	})
	if err != nil {
		t.Fatal(err)
	}
	peer, err := channel.New(channel.Config{EncryptKey: r2i, DecryptKey: i2r, LocalNodeID: peerNodeID, PeerNodeID: 0x1111, PeerSessionID: 0x0101})
	if err != nil {
		t.Fatal(err)
	}
	return &scripted{mgr: m, clock: clock, conn: conn, session: s, peer: peer}
}

// msg is one message the manager sent, to the address to.
type msg struct {
	hdr     message.Header
	proto   message.ProtocolHeader
	payload []byte
	to      *net.UDPAddr
}

// next returns the next message the manager sent, skipping standalone
// acknowledgements.
func (s *scripted) next(t *testing.T) msg {
	t.Helper()
	for {
		select {
		case b := <-s.conn.ch:
			hdr, hl, err := message.UnmarshalHeader(b)
			if err != nil {
				t.Fatal(err)
			}
			plain, _, err := s.peer.Decrypt(&hdr, b[hl:])
			if err != nil {
				t.Fatal(err)
			}
			proto, pl, err := message.UnmarshalProtocolHeader(plain)
			if err != nil {
				t.Fatal(err)
			}
			if proto.ProtocolID == 0 && proto.Opcode == 0x10 { // standalone ack
				continue
			}
			return msg{hdr: hdr, proto: proto, payload: plain[pl:], to: s.conn.dest(uint32(hdr.MessageCounter))}
		case <-time.After(5 * time.Second):
			t.Fatal("the manager sent nothing")
			return msg{}
		}
	}
}

// reply answers to with a reliable message of the peer on its exchange,
// acknowledging it.
func (s *scripted) reply(t *testing.T, to msg, protocol uint16, opcode uint8, payload []byte) {
	t.Helper()
	s.send(t, message.ProtocolHeader{NeedsAck: true, HasAck: true, AckCounter: to.hdr.MessageCounter, Opcode: opcode, ExchangeID: to.proto.ExchangeID, ProtocolID: protocol}, payload)
}

// ack sends a standalone acknowledgement of to.
func (s *scripted) ack(t *testing.T, to msg) {
	t.Helper()
	s.send(t, message.ProtocolHeader{HasAck: true, AckCounter: to.hdr.MessageCounter, Opcode: 0x10, ExchangeID: to.proto.ExchangeID}, nil)
}

func (s *scripted) send(t *testing.T, proto message.ProtocolHeader, payload []byte) {
	t.Helper()
	s.counter++
	hdr := message.Header{SessionID: 0x0101, MessageCounter: 0x100 + s.counter}
	sealed, err := s.peer.Encrypt(&hdr, append(headerBytes(proto), payload...))
	if err != nil {
		t.Fatal(err)
	}
	s.sent = hdr.MessageCounter
	s.mgr.HandleMessage(append(headerBytes(hdr), sealed...), route.FromUDPAddr(peerAddr))
}

// attachRoute attaches ch to mgr and returns its route; a refusal fails
// the test.
func attachRoute(t *testing.T, mgr *exchange.Manager, ch exchange.Channel) route.Route {
	t.Helper()
	r, err := mgr.AttachChannel(ch)
	if err != nil {
		t.Error(err)
	}
	return r
}
