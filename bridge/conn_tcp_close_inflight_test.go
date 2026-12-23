// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/transport/tcp"
)

// TestTCPCloseEvictsSessionBoundByHandlerInFlight: a handler that passed
// the reader's closed check before the connection closed and binds a
// session after the close-time eviction ran leaves no route behind — the
// session it bound is evicted once the handler returned. matter.js
// delivers nothing on a closed channel and evicts every session whose
// transport channel is the closed one (TcpChannel.ts:196-198;
// ExchangeManager.ts:707-722, :724-740 at effbe2151).
//
// The listener is the test's own, so the handler can be parked across the
// close; behind the park run the bridge's own receive steps (routeFor,
// then dispatch — conn.go receive), and the close path is the bridge's
// handleTCPClose. The bridge closes the connection itself, as its idle
// timer, its last-session close or Stop do: a close the peer causes is
// held until the message in dispatch released its turn (transport/tcp
// conn.go awaitDelivery). Each case takes a route before it parks — the
// route an earlier message on the connection left — and its removal is
// how the test sees the close-time eviction ran before the handler goes on.
func TestTCPCloseEvictsSessionBoundByHandlerInFlight(t *testing.T) {
	t.Run("route taken before the close, session bound after it", func(t *testing.T) {
		testTCPCloseInFlight(t, func(b *Bridge, c *tcp.Conn, route peerRoute, msg []byte, release func()) {
			ctx := sessionturn.With(b.handlerContext(), release)
			_ = b.dispatch(ctx, msg, route)
		})
	})
	t.Run("route taken after the close", func(t *testing.T) {
		testTCPCloseInFlight(t, func(b *Bridge, c *tcp.Conn, _ peerRoute, msg []byte, release func()) {
			b.handleTCPMessage(c, msg, release)
		})
	})
}

// testTCPCloseInFlight parks the handler of one InvokeRequest across the
// connection's close and then runs resume, which serves it.
func testTCPCloseInFlight(t *testing.T, resume func(b *Bridge, c *tcp.Conn, route peerRoute, msg []byte, release func())) {
	t.Helper()
	h := newTCPHarness(t)
	b := h.bridge

	l, err := tcp.Listen(tcp.Config{LocalAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	parked := make(chan *tcp.Conn, 1)
	unpark := make(chan struct{})
	var unparkOnce sync.Once
	handled := make(chan struct{})
	handler := func(c *tcp.Conn, msg []byte, release func()) {
		route := b.routeFor(c)
		parked <- c
		<-unpark
		resume(b, c, route, msg, release)
		close(handled)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.Serve(ctx, handler, b.handleTCPClose)
	}()
	t.Cleanup(func() {
		cancel()
		unparkOnce.Do(func() { close(unpark) })
		<-served
	})

	var d tcp.Dialer
	client, err := d.Dial(context.Background(), l.Addr().String(), func(*tcp.Conn, []byte, func()) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	if err := client.Send(h.sealedInvoke(0x311)); err != nil {
		t.Fatal(err)
	}
	server := recvWall(t, parked, "the handler never ran")

	_ = server.Close(context.Background())
	// handleTCPClose runs on the connection's reader once it returns,
	// and marks nothing a test could wait on but the route's removal.
	pollWall(t, "the close-time eviction", func() bool {
		_, ok := b.routes.loadConn(server)
		return !ok
	})

	// The handler goes on: its message binds the session to a route of
	// the closed connection.
	unparkOnce.Do(func() { close(unpark) })
	recvWall(t, handled, "the handler never returned")

	h.awaitRegistryClose(uint16(harnessLocalSessionID))
	if _, ok := b.routes.loadPeer(harnessLocalSessionID); ok {
		t.Fatal("evicted session still has a route")
	}
	if _, ok := b.routes.loadConn(server); ok {
		t.Fatal("the closed connection's route outlived the close")
	}
}
