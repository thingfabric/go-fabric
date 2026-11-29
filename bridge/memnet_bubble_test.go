// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/internal/udpseam"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The bubble harness (#654): a test whose sockets only carry its
// messages runs in a testing/synctest bubble, and every bridge the
// harnesses start serves an in-memory network (internal/memnet) instead
// of a kernel socket. The network belongs to the bridge: each harness
// opens one of its own and hands it out beside the bridge, the test's
// peers open on it, and a test with several bridges passes one network
// to each. In a bubble the clock is the bubble's, which moves only when
// every goroutine of the bubble is durably blocked, so a budget cannot
// run out under load; on any network the addresses are its own, so no
// datagram of another test reaches it. A test whose socket is the
// subject (TCP, binding, ports) stays on kernel sockets.
//
// testing/synctest forbids t.Run and t.Parallel inside a bubble: a test
// calls t.Parallel before [inBubble], and each subtest opens a bubble of
// its own.

// inBubble runs body in a synctest bubble.
func inBubble(t *testing.T, body func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, body)
}

// newTestNet is an empty in-memory network. Opened in a bubble, its
// sockets block durably there and its read deadlines run on the bubble's
// clock.
func newTestNet() *memnet.Network { return memnet.New(memnet.Options{}) }

// deadlineConn is a peer socket a test reads with a deadline: a
// [memnet.Conn], or a kernel *net.UDPConn in a test whose socket is the
// subject.
type deadlineConn interface {
	udpseam.PacketConn
	SetReadDeadline(t time.Time) error
}

// memPeer opens a peer socket on n, closed with the test.
func memPeer(t *testing.T, n *memnet.Network) *memnet.Conn {
	t.Helper()
	c, err := n.Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// memListener is a transport/udp listener on n, closed with the test:
// for a test that wires a bridge's listener by hand.
func memListener(t *testing.T, n *memnet.Network) *udp.Listener {
	t.Helper()
	l, ok := udpseam.NewListener(memPeer(t, n)).(*udp.Listener)
	if !ok {
		t.Fatal("udpseam.NewListener returned no *udp.Listener")
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// silentPeer is the address of a peer on n that never answers: a socket
// nobody reads.
func silentPeer(t *testing.T, n *memnet.Network) *net.UDPAddr {
	t.Helper()
	return memPeer(t, n).UDPAddr()
}

// serveOn makes b's Start serve a socket on n instead of binding a
// kernel one (the seam of bridgeseam.UseListener); b must not be
// started, and must not take TCP connections, whose listener is a
// kernel one.
func serveOn(t *testing.T, b *Bridge, n *memnet.Network) {
	t.Helper()
	if b.cfg.TCP.Incoming {
		t.Fatal("a bridge with TCP incoming binds kernel sockets; it does not serve an in-memory network")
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

// serveInMemory makes b's Start serve a network of its own ([serveOn] on
// a fresh [newTestNet]): for a test that starts a bridge by hand and
// sends it nothing.
func serveInMemory(t *testing.T, b *Bridge) *memnet.Network {
	t.Helper()
	n := newTestNet()
	serveOn(t, b, n)
	return n
}

// startOn builds a bridge with snap, adv and cfg serving n, lets
// configure attach its collaborators, starts it and stops it with the
// test.
func startOn(t *testing.T, n *memnet.Network, snap Snapshotter, adv mdns.Advertiser, cfg Config, configure func(*Bridge)) *Bridge {
	t.Helper()
	return startOnLogged(t, n, snap, adv, cfg, nil, configure)
}

// startOnLogged is [startOn] with the bridge's logger.
func startOnLogged(t *testing.T, n *memnet.Network, snap Snapshotter, adv mdns.Advertiser, cfg Config, log *slog.Logger, configure func(*Bridge)) *Bridge {
	t.Helper()
	b, err := New(snap, adv, cfg, log)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	serveOn(t, b, n)
	if configure != nil {
		configure(b)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = b.Stop(stopCtx)
	})
	return b
}

// bridgeUDPAddr is b's address on its network.
func bridgeUDPAddr(t *testing.T, b *Bridge) *net.UDPAddr {
	t.Helper()
	a, err := net.ResolveUDPAddr("udp", b.LocalAddr())
	if err != nil {
		t.Fatalf("the bridge's address %q: %v", b.LocalAddr(), err)
	}
	return a
}

// settleBudget is how much bubble time [settle] lets pass before it
// gives up: virtual time, so it is a bound on the timers the condition
// may wait for, not on a machine's speed.
const settleBudget = 30 * time.Second

// settle is how a test in a bubble waits for a condition: it waits until every goroutine of the
// bubble is durably blocked and checks cond; while cond does not hold it
// lets the bubble's clock move to the next instant a timer can fire and
// settles again, for up to [settleBudget] of bubble time.
func settle(t *testing.T, what string, cond func() bool) {
	t.Helper()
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

// advance lets d of bubble time pass once every goroutine of the bubble
// is durably blocked: what a test stamps after it is later than what it
// stamped before. It must run in a bubble (synctest.Wait panics outside
// one), so its sleep is never a wall-clock wait.
func advance(d time.Duration) {
	synctest.Wait()
	time.Sleep(d)
}

// recvWithin is the next value of ch, or ok false when ch is closed; it
// fails the test with what when nothing arrives within d of bubble time.
// It must run in a bubble, like [advance].
func recvWithin[T any](t *testing.T, ch <-chan T, d time.Duration, what string) (v T, ok bool) {
	t.Helper()
	synctest.Wait()
	select {
	case v, ok = <-ch:
		return v, ok
	case <-time.After(d):
		t.Fatalf("%s: nothing within %v of bubble time", what, d)
		return v, false
	}
}

// quietFor fails the test with what when ch yields within d of bubble
// time. It must run in a bubble, like [advance].
func quietFor[T any](t *testing.T, ch <-chan T, d time.Duration, what string) {
	t.Helper()
	synctest.Wait()
	select {
	case v := <-ch:
		t.Fatalf("%s: %+v", what, v)
	case <-time.After(d):
	}
}
