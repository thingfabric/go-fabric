// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"bytes"
	"crypto/rand"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
)

// fakeClock is the test clock, a [clocktest.Fake]: timers fire, in order,
// inside Advance.
type fakeClock struct{ *clocktest.Fake }

func newFakeClock() *fakeClock { return &fakeClock{clocktest.New(time.Unix(4_000_000, 0))} }

// live counts the timers neither fired nor stopped.
func (c *fakeClock) live() int { return c.Pending() }

// eventually polls cond until it holds or ten seconds pass. It is the
// package's one wall-clock poll: wiring_test.go and node_test.go run the
// manager on UDP loopback sockets (udp.New on 127.0.0.1), which no
// synctest bubble holds; inside a bubble its sleep is virtual.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// receive waits for a value on ch under [eventually]'s bound, the
// package's one wall-clock poll.
func receive[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	var v T
	eventually(t, what, func() bool {
		select {
		case v = <-ch:
			return true
		default:
			return false
		}
	})
	return v
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// deviceConn is the manager's socket in a test: every datagram goes to the
// scripted device.
type deviceConn struct{ dev *scriptedDevice }

func (c *deviceConn) Send(_ *net.UDPAddr, payload []byte) error {
	c.dev.receive(append([]byte(nil), payload...))
	return nil
}

var deviceAddr = &net.UDPAddr{IP: net.ParseIP("fd00::2"), Port: 5540}

// imRequest is one IM request the scripted device received.
type imRequest struct {
	opcode  uint8
	payload []byte
}

// scriptedDevice is the far side of one secure session: it acknowledges
// every reliable message and answers IM requests through handle.
type scriptedDevice struct {
	mgr     *exchange.Manager
	ch      *channel.Session
	session uint16
	handle  func(req imRequest) (opcode uint8, payload []byte, ok bool)
	// lose, when set, is asked before handle: true drops the datagram as
	// the network would — the device neither acknowledges nor answers it.
	lose func(req imRequest) bool

	// params are the session parameters the device stated; nil states none.
	params *sessionparams.Parameters

	mu      sync.Mutex
	counter datatype.MessageCounter
	inbox   chan []byte
	// stop, when set, ends run without closing inbox (newLossyTestFlow's
	// cleanup), so a synctest bubble's device goroutine exits with it.
	stop chan struct{}
	// received counts the datagrams the manager sent the device.
	received atomic.Int32
}

// newScriptedSession registers a secure session on mgr whose peer is a
// scripted device answering through handle.
func newScriptedSession(t *testing.T, mgr *exchange.Manager, dev *scriptedDevice) *exchange.Session {
	t.Helper()
	i2r, r2i := make([]byte, 16), make([]byte, 16)
	_, _ = rand.Read(i2r)
	_, _ = rand.Read(r2i)
	s, err := mgr.NewSecureSession(exchange.SecureSessionConfig{
		ID: datatype.SessionID(dev.session), Route: route.FromUDPAddr(deviceAddr),
		Channel:              channel.Config{EncryptKey: i2r, DecryptKey: r2i, LocalNodeID: 0, PeerNodeID: 0, PeerSessionID: datatype.SessionID(0x7000 + dev.session)},
		PeerParameters:       exchange.PeerParameters(dev.params),
		AttestationChallenge: bytes.Repeat([]byte{0xCC}, 16),
		SuppressPeerLoss:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dev.ch, err = channel.New(channel.Config{EncryptKey: r2i, DecryptKey: i2r, PeerSessionID: datatype.SessionID(dev.session)})
	if err != nil {
		t.Fatal(err)
	}
	dev.mgr = mgr
	return s
}

// receive takes one datagram of the manager, synchronously from its send.
func (d *scriptedDevice) receive(b []byte) {
	d.received.Add(1)
	d.inbox <- b
}

// run serves the inbox until it closes or stop does.
func (d *scriptedDevice) run() {
	for {
		var b []byte
		select {
		case <-d.stop:
			return
		case in, ok := <-d.inbox:
			if !ok {
				return
			}
			b = in
		}
		hdr, hl, err := message.UnmarshalHeader(b)
		if err != nil {
			continue
		}
		plain, _, err := d.ch.Decrypt(&hdr, b[hl:])
		if err != nil {
			continue
		}
		proto, pl, err := message.UnmarshalProtocolHeader(plain)
		if err != nil {
			continue
		}
		if proto.ProtocolID == 0 && proto.Opcode == 0x10 { // standalone ack
			continue
		}
		req := imRequest{opcode: proto.Opcode, payload: plain[pl:]}
		if d.lose != nil && d.lose(req) {
			continue
		}
		op, payload, ok := d.handle(req)
		reply := message.ProtocolHeader{HasAck: true, AckCounter: hdr.MessageCounter, ExchangeID: proto.ExchangeID, ProtocolID: proto.ProtocolID}
		if ok {
			reply.NeedsAck, reply.Opcode = true, op
		} else {
			if !proto.NeedsAck {
				continue
			}
			reply.ProtocolID, reply.Opcode = 0, 0x10
		}
		d.send(reply, payload)
	}
}

func (d *scriptedDevice) send(proto message.ProtocolHeader, payload []byte) {
	d.mu.Lock()
	d.counter++
	hdr := message.Header{SessionID: datatype.SessionID(d.session), MessageCounter: 0x1000 + d.counter}
	d.mu.Unlock()
	sealed, err := d.ch.Encrypt(&hdr, append(headerBytes(proto), payload...))
	if err != nil {
		return
	}
	go d.mgr.HandleMessage(append(headerBytes(hdr), sealed...), route.FromUDPAddr(deviceAddr))
}
