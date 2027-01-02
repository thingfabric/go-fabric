// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tcp

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// TestConnWaitReturnsForAConnClosedBeforeItsReaderRan pins the sentence in
// Conn.Wait's doc: a connection that is closed before serve started has no
// reader and no handler to wait for, so Wait returns nil at once. Before,
// served was closed by serve alone and Wait blocked until its context
// ended. A serve that starts after the close returns without a second
// close of served.
func TestConnWaitReturnsForAConnClosedBeforeItsReaderRan(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	nc := &countedReads{Conn: tcpChannelPipe{b, &net.TCPAddr{IP: net.ParseIP("::1"), Port: 5540}}}
	c := newConn(nc, 0, true, nil, nil)
	if err := c.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The bound is wall time only when Wait does not return at once.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("Wait on a connection closed before its reader ran = %v, want nil at once", err)
	}
	c.serve(func(*Conn, []byte, func()) { t.Error("a handler ran on a closed connection") })
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("Wait after a late serve = %v, want nil", err)
	}
	if n := nc.reads.Load(); n != 0 {
		t.Errorf("the reader read %d times after Wait returned", n)
	}
}

// countedReads counts the reads of a connection.
type countedReads struct {
	net.Conn
	reads atomic.Int32
}

func (c *countedReads) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.Conn.Read(p)
}

// TestListenerWaitIdleWaitsForTheHandlers pins the owners of a TCP
// connection's goroutines (ADR 0026 principle 5): the reader returns only after
// every handler call it started, Conn.Wait waits for it, and the
// listener's WaitIdle waits for every accepted connection — bounded by
// its context while a handler still runs. Close itself does not wait, so
// a handler may close its own connection.
func TestListenerWaitIdleWaitsForTheHandlers(t *testing.T) {
	release := make(chan struct{})
	got := make(chan *Conn, 1)
	var returned atomic.Bool
	l, closed := startListener(t, func(c *Conn, _ []byte, _ func()) {
		got <- c
		<-release
		returned.Store(true)
	}, 0)
	c := dialRaw(t, l)
	if _, err := c.Write(frameOf([]byte{1})); err != nil {
		t.Fatal(err)
	}
	conn := <-got
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	<-closed
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.WaitIdle(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitIdle with a handler running = %v, want context.Canceled", err)
	}
	if err := conn.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Conn.Wait with a handler running = %v, want context.Canceled", err)
	}
	close(release)
	if err := conn.Wait(context.Background()); err != nil {
		t.Fatalf("Conn.Wait: %v", err)
	}
	if !returned.Load() {
		t.Fatal("Conn.Wait returned before the handler did")
	}
	if err := l.WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
}

// TestDialedConnWait: the dialer's caller owns the connection; Close and
// Wait leave nothing running.
func TestDialedConnWait(t *testing.T) {
	l, _ := startListener(t, func(*Conn, []byte, func()) {}, 0)
	var d Dialer
	conn, err := d.Dial(context.Background(), l.Addr().String(), func(*Conn, []byte, func()) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := conn.Wait(context.Background()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// panickingReadConn is a connection whose Read panics.
type panickingReadConn struct{ tcpChannelPipe }

func (panickingReadConn) Read([]byte) (int, error) { panic("read boom") }

// TestConnServeRecoversAReaderPanic: a panic in the connection's read
// loop — the framing of untrusted bytes runs there — closes that
// connection and is logged and counted like a handler panic, instead of
// ending the process from a goroutine nothing recovers.
func TestConnServeRecoversAReaderPanic(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	var panics panicCounter
	var hooked atomic.Int32
	panics.set(func() { hooked.Add(1) })
	nc := panickingReadConn{tcpChannelPipe{b, &net.TCPAddr{IP: net.ParseIP("::1"), Port: 5540}}}
	c := newConn(nc, 0, true, nil, &panics)
	go c.serve(func(*Conn, []byte, func()) {})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("Wait after a reader panic: %v", err)
	}
	if !c.isClosed() {
		t.Error("connection still open after its reader panicked")
	}
	if got := panics.n.Load(); got != 1 || hooked.Load() != 1 {
		t.Errorf("recovered = %d, hook ran %d times, want 1 and 1", got, hooked.Load())
	}
}

// TestConnCloseWithAnExpiredContextReleases (#739, ADR 0026 principle 5): Close
// waits for nothing, so a ctx already done closes the connection the same
// way — the socket shut, the reader ended, Wait returning — and a handler
// may close its own connection with it.
func TestConnCloseWithAnExpiredContextReleases(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	c := newConn(tcpChannelPipe{b, &net.TCPAddr{IP: net.ParseIP("::1"), Port: 5540}}, 0, true, nil, nil)
	closedOwn := make(chan error, 1)
	go c.serve(func(c *Conn, _ []byte, _ func()) { closedOwn <- c.Close(expired) })
	if _, err := a.Write(frameOf([]byte{1})); err != nil {
		t.Fatal(err)
	}
	if err := <-closedOwn; err != nil {
		t.Fatalf("Close from the handler with an expired ctx = %v, want nil", err)
	}
	select {
	case <-c.Closed():
	default:
		t.Fatal("Close with an expired ctx left the connection open")
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if err := c.Wait(ctx); err != nil {
		t.Fatalf("Wait after Close = %v, want the reader ended", err)
	}
	if err := c.Close(expired); err != nil {
		t.Fatalf("a second Close = %v, want nil", err)
	}
}

// TestWaitIdleWithNothingRunning: a listener that runs no handler is idle, whatever
// the state of the context that bounds the wait.
func TestWaitIdleWithNothingRunning(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 200 {
		if err := (&Listener{}).WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle = %v, want nil", err)
		}
	}
}
