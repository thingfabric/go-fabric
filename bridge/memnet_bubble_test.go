// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/udpseam"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The bubble harness (#654): a test whose sockets only carry its
// messages runs in a testing/synctest bubble on an in-memory network of
// its own (internal/memnet). Its clock is the bubble's, which moves only
// when every goroutine of the bubble is durably blocked, so a budget
// cannot run out under load, and its addresses are its own, so no
// datagram of another test reaches it. A test whose socket is the
// subject (TCP, binding, ports) stays on kernel sockets.
//
// testing/synctest forbids t.Run and t.Parallel inside a bubble: a test
// calls t.Parallel before [inBubble], and each subtest opens a bubble of
// its own.

// bubbleNets is the network of every running bubble, by the bubble's
// *testing.T: the rigs shared with kernel-socket tests
// ([startResumeDevice], [newFakeController], [newUndeliveredReportRig])
// open their sockets on it when they run in a bubble.
var bubbleNets sync.Map // *testing.T → *memnet.Network

// inBubble runs body in a synctest bubble with an in-memory network of
// its own.
func inBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		bubbleNets.Store(t, memnet.New(memnet.Options{}))
		t.Cleanup(func() { bubbleNets.Delete(t) })
		body(t)
	})
}

// bubbleNet is the in-memory network of the bubble t runs in, or nil for
// a test outside [inBubble].
func bubbleNet(t *testing.T) *memnet.Network {
	n, _ := bubbleNets.Load(t)
	nw, _ := n.(*memnet.Network)
	return nw
}

// mustBubbleNet is [bubbleNet] for a helper that runs in a bubble only.
func mustBubbleNet(t *testing.T) *memnet.Network {
	t.Helper()
	n := bubbleNet(t)
	if n == nil {
		t.Fatal("not in a bubble of inBubble")
	}
	return n
}

// deadlineConn is a peer socket a test reads with a deadline: a kernel
// *net.UDPConn outside a bubble, a [memnet.Conn] in one.
type deadlineConn interface {
	udpseam.PacketConn
	SetReadDeadline(t time.Time) error
}

// silentPeer is the address of a peer that never answers: a socket on
// the bubble's network nobody reads, or a kernel one outside a bubble.
func silentPeer(t *testing.T) *net.UDPAddr {
	t.Helper()
	if bubbleNet(t) != nil {
		return memPeer(t).UDPAddr()
	}
	_, addr := newSubscribeTestPeer(t)
	return addr
}

// memPeer opens a peer socket on the bubble's network, closed with the
// test.
func memPeer(t *testing.T) *memnet.Conn {
	t.Helper()
	c, err := mustBubbleNet(t).Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// serveOnBubbleNet makes b's Start serve a socket on the bubble's
// network instead of binding a kernel one (the seam of
// bridgeseam.UseListener); b must not be started, and must not take TCP
// connections, whose listener is a kernel one.
func serveOnBubbleNet(t *testing.T, b *Bridge) {
	t.Helper()
	n := mustBubbleNet(t)
	if b.cfg.TCP.Incoming {
		t.Fatal("a bridge with TCP incoming binds kernel sockets; it does not run in a bubble")
	}
	open := func() (*udp.Listener, error) {
		c, err := n.Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return nil, err
		}
		l, _ := udpseam.NewListener(c).(*udp.Listener)
		return l, nil
	}
	b.openUDP.Store(&open)
}

// startInBubble builds a bridge with cfg on the bubble's network, lets
// configure attach its collaborators, starts it and stops it with the
// test.
func startInBubble(t *testing.T, cfg Config, configure func(*Bridge)) *Bridge {
	t.Helper()
	b, err := New(wbEmptySnapshotter, mdns.NewNoop(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	serveOnBubbleNet(t, b)
	if configure != nil {
		configure(b)
	}
	if err := b.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop(context.Background()) })
	return b
}

// settleBudget is how much bubble time [settle] lets pass before it
// gives up: virtual time, so it is a bound on the timers the condition
// may wait for, not on a machine's speed.
const settleBudget = 30 * time.Second

// settle is [waitFor] in a bubble: it waits until every goroutine of the
// bubble is durably blocked and checks cond; while cond does not hold it
// lets the bubble's clock move to the next instant a timer can fire and
// settles again, for up to [settleBudget] of bubble time.
func settle(t *testing.T, what string, cond func() bool) {
	t.Helper()
	mustBubbleNet(t)
	deadline := time.Now().Add(settleBudget)
	for {
		synctest.Wait()
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("%s: not after %v of bubble time", what, settleBudget)
		}
		time.Sleep(time.Millisecond)
	}
}
