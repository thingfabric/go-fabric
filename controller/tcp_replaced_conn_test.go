// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/tcp"
)

// TestControllerConnectsAgainAfterItsIdleTCPConnectionWasReplaced: a
// device at its bound of inbound TCP connections gives the place of a
// connection idle past the secure session's idle timeout to a new one
// (review II, R2-P3-dr-net-02). The controller whose connection it was
// loses the session on it and, for its next interaction over TCP, opens a
// new connection and a new session.
func TestControllerConnectsAgainAfterItsIdleTCPConnectionWasReplaced(t *testing.T) {
	t.Parallel()
	tp := newTCPPairWith(t, fabrictest.ControllerOptions{TCP: controller.TCPConfig{Outgoing: true}},
		&node.TCPConfig{Incoming: true, Outgoing: true, MaxInboundConnections: 1})
	large := true
	readLarge := func() {
		t.Helper()
		tp.run(t, func(ctx context.Context) error {
			var req client.ReadRequest
			req.Attributes = []client.AttributePath{client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)}
			req.LargeMessage = &large
			_, err := tp.n.Read(ctx, req)
			return err
		})
	}
	readLarge()
	p := tp.peer(t)
	first := p.NewestSessionOn(route.TransportTCP)
	if first == nil {
		t.Fatal("no TCP session after a large-message read")
	}

	// The site's clock steps past the grace without firing a timer, so no
	// session is reaped for idleness: what closes the connection is the
	// device's listener, which a further connection reaches at its bound.
	//
	// The device counts a report it sent as the session's traffic once the
	// socket write returned (transport/tcp Conn.Send, markSentSession), which
	// can be after this test read the report and stepped the clock: the
	// note then reads the stepped clock, the connection is not idle, and the
	// listener refuses the new connection — closes it at once — instead of
	// giving it the place. A refused connection is retried after another
	// step; the late note has been taken by then. A slow runner (linux/386
	// in CI) hit the window; a delay injected before the note reproduced it.
	fake := tp.site.Fake()
	a := tp.dev.Addr()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var other net.Conn
	for attempt := 1; other == nil; attempt++ {
		fake.Set(fake.Now().Add(operational.SessionIdleTimeout + time.Second))
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.IP.String(), strconv.Itoa(a.Port)))
		if err != nil {
			t.Fatal(err)
		}
		refused := make(chan struct{})
		go func() {
			_, _ = c.Read(make([]byte, 1))
			close(refused)
		}()
		select {
		case <-first.Closing():
			other = c
		case <-refused:
			_ = c.Close()
			if attempt == 3 {
				t.Fatal("the device refused a new connection three times instead of giving it the idle connection's place")
			}
		case <-ctx.Done():
			_ = c.Close()
			t.Fatal("the controller's TCP session stayed open after the device gave its idle connection's place to a new one")
		}
	}
	defer func() { _ = other.Close() }()
	// The silent connection now holds the one place; past the age that
	// spares a fresh connection (a fraction of tcp.NewConnectionIdleTimeout,
	// review II R2-P6-bound-0203) the controller's next connection takes it.
	fake.Set(fake.Now().Add(tcp.NewConnectionIdleTimeout / 2))

	readLarge()
	again := p.NewestSessionOn(route.TransportTCP)
	if again == nil || again == first {
		t.Fatalf("after its connection was replaced, the controller read over TCP without a new session (%v)", again)
	}
}
