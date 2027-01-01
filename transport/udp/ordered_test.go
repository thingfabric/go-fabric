// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

// barrierByte is the first byte of a test datagram of the barrier stream.
const barrierByte = 0xFF

// keyOf reads a test datagram's stream key from its first byte; a 0 byte
// has no key, [barrierByte] is the barrier stream's.
func keyOf(buf []byte) (key uint32, barrier, ok bool) {
	if len(buf) == 0 || buf[0] == 0 {
		return 0, false, false
	}
	return uint32(buf[0]), buf[0] == barrierByte, true
}

// TestServeOrderedKeepsAStreamInOrder: a slow handler holds up the datagrams
// behind it on its own stream, not those of another; once it releases its
// turn, the next one is handled beside it.
func TestServeOrderedKeepsAStreamInOrder(t *testing.T) {
	a, b := newLoopbackPair(t)
	var mu sync.Mutex
	var seen []string
	released := make(chan struct{})
	finish := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = a.ServeOrdered(ctx, keyOf, func(buf []byte, _ *net.UDPAddr, release func()) {
			switch string(buf[1:]) {
			case "slow":
				time.Sleep(100 * time.Millisecond)
			case "waits":
				release()
				close(released)
				<-finish
			}
			mu.Lock()
			seen = append(seen, string(buf))
			mu.Unlock()
		})
	}()
	send := func(s string) {
		if err := b.Send(a.LocalAddr(), []byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	send("\x01slow")
	send("\x01fast")
	send("\x02other")
	send("\x01waits")
	send("\x01after")
	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Fatal("the releasing handler never ran")
	}
	poll(3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 4
	})
	close(finish)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	pos := map[string]int{}
	for i, s := range seen {
		pos[s] = i
	}
	if len(seen) != 5 {
		t.Fatalf("handled %q, want five datagrams", seen)
	}
	if pos["\x02other"] > pos["\x01fast"] {
		t.Errorf("stream 2 waited for stream 1's slow handler: %q", seen)
	}
	if pos["\x01slow"] > pos["\x01fast"] {
		t.Errorf("stream 1 out of order: %q", seen)
	}
	if pos["\x01after"] > pos["\x01waits"] {
		t.Errorf("the datagram after a released turn waited for the handler to return: %q", seen)
	}
}

// A datagram without a key is handled concurrently, as Serve handles it,
// and a nil handler is refused.
func TestServeOrderedUnkeyedAndNil(t *testing.T) {
	a, b := newLoopbackPair(t)
	if err := a.ServeOrdered(context.Background(), keyOf, nil); err == nil {
		t.Error("nil handler accepted")
	}
	got := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = a.ServeOrdered(ctx, keyOf, func(buf []byte, _ *net.UDPAddr, release func()) {
			release()
			release() // idempotent
			got <- string(buf)
		})
	}()
	if err := b.Send(a.LocalAddr(), []byte("\x00plain")); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "\x00plain" {
			t.Errorf("got %q", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("an unkeyed datagram was not handled")
	}
}

// The backlog behind one key is bounded.
func TestOrderedBacklogBound(t *testing.T) {
	block := make(chan struct{})
	o := newOrderedDispatch(keyOf, func([]byte, *net.UDPAddr, func()) { <-block })
	l := &Listener{}
	for range maxOrderedBacklog + 10 {
		o.enqueue(l, 1, false, []byte{1}, nil)
	}
	o.mu.Lock()
	n := len(o.queues[1].items)
	o.mu.Unlock()
	close(block)
	if n > maxOrderedBacklog {
		t.Errorf("backlog %d, want at most %d", n, maxOrderedBacklog)
	}
}

// TestOrderedDispatchSharesTheConcurrencyBudget: datagrams of many
// distinct streams — a flood of forged session ids — are bounded by
// maxConcurrentDispatch in total, not one budget per stream; beyond it
// they are dropped and no queue is left behind for them.
func TestOrderedDispatchSharesTheConcurrencyBudget(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	started := 0
	o := newOrderedDispatch(keyOf, func([]byte, *net.UDPAddr, func()) {
		mu.Lock()
		started++
		mu.Unlock()
		<-block
	})
	l := &Listener{}
	const flood = maxConcurrentDispatch + 500
	for i := range flood {
		key := uint32(i + 1)
		o.enqueue(l, key, false, []byte{1}, nil)
	}
	o.mu.Lock()
	pending, queues := o.pending, len(o.queues)
	o.mu.Unlock()
	if pending != maxConcurrentDispatch || queues > maxConcurrentDispatch {
		t.Errorf("pending %d, queues %d; want %d pending and at most as many queues", pending, queues, maxConcurrentDispatch)
	}
	close(block)
	poll(5*time.Second, func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		pending = o.pending
		return pending == 0
	})
	mu.Lock()
	defer mu.Unlock()
	if pending != 0 || started != maxConcurrentDispatch {
		t.Errorf("after the release: pending %d, handled %d; want 0 and %d", pending, started, maxConcurrentDispatch)
	}
}

// TestWaitIdleWaitsForRunningHandlers: WaitIdle returns only once every
// dispatched handler — ordered and unordered — has returned, and gives
// up with ctx.
func TestWaitIdleWaitsForRunningHandlers(t *testing.T) {
	block := make(chan struct{})
	o := newOrderedDispatch(keyOf, func([]byte, *net.UDPAddr, func()) { <-block })
	l := &Listener{}
	o.enqueue(l, 7, false, []byte{7}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := l.WaitIdle(ctx); err == nil {
		t.Fatal("WaitIdle returned while a handler was still running")
	}
	close(block)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if err := l.WaitIdle(ctx2); err != nil {
		t.Fatalf("WaitIdle after the handler returned: %v", err)
	}
}

// TestOrderedBacklogLeavesRoomForAnotherSource: the stream key is read
// before any decryption, so a party may flood forged datagrams carrying an
// active session's id from its own address — here from two ports, which
// count as one source. Alone it fills the backlog; the genuine peer's
// datagrams then take the places of the flooder's newest (the longest
// sub-queue's).
func TestOrderedBacklogLeavesRoomForAnotherSource(t *testing.T) {
	block, started := make(chan struct{}), make(chan struct{})
	var once sync.Once
	o := newOrderedDispatch(keyOf, func([]byte, *net.UDPAddr, func()) {
		once.Do(func() { close(started) })
		<-block
	})
	l := &Listener{}
	flooder := []*net.UDPAddr{{IP: net.ParseIP("fe80::bad"), Port: 5540}, {IP: net.ParseIP("fe80::bad"), Port: 5541}}
	peer := &net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540}
	o.enqueue(l, 1, false, []byte{1}, flooder[0])
	<-started // the first one runs; the rest queue behind it
	for i := range maxOrderedBacklog + 49 {
		o.enqueue(l, 1, false, []byte{1}, flooder[i%2])
	}
	o.mu.Lock()
	alone := len(o.queues[1].items)
	o.mu.Unlock()
	if alone != maxOrderedBacklog {
		t.Fatalf("a source alone queued %d, want the whole backlog %d", alone, maxOrderedBacklog)
	}
	const peerSends = 3
	for i := range peerSends {
		o.enqueue(l, 1, false, []byte{1, 2}, peer)
		o.enqueue(l, 1, false, []byte{1}, flooder[i%2])
	}
	o.mu.Lock()
	var fromPeer, fromFlooder int
	for _, it := range o.queues[1].items {
		if it.src == peer {
			fromPeer++
		} else {
			fromFlooder++
		}
	}
	// Read while the handler still blocks: once block is closed the drain
	// takes the queued ones and pending falls.
	pending := o.pending
	o.mu.Unlock()
	close(block)
	if fromPeer != peerSends {
		t.Fatalf("%d of the peer's %d datagrams queued behind %d forged ones", fromPeer, peerSends, fromFlooder)
	}
	if fromPeer+fromFlooder != maxOrderedBacklog {
		t.Fatalf("backlog %d, want %d", fromPeer+fromFlooder, maxOrderedBacklog)
	}
	if pending != maxOrderedBacklog+1 { // the queued ones and the one running
		t.Fatalf("pending %d after displacements, want %d", pending, maxOrderedBacklog+1)
	}
}

// TestAHandlerPastItsTurnHoldsNoPlace: the handlers that gave their turn up and run
// on, as many as there are places and more, keep no datagram of another stream out;
// WaitIdle still waits for them.
func TestAHandlerPastItsTurnHoldsNoPlace(t *testing.T) {
	block := make(chan struct{})
	served := make(chan struct{})
	const other = maxConcurrentDispatch + 2
	o := newOrderedDispatch(keyOf, func(buf []byte, _ *net.UDPAddr, release func()) {
		if buf[0] == 2 {
			close(served)
			return
		}
		release()
		<-block
	})
	l := &Listener{}
	waiting := func() int {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.pending
	}
	for i := range maxConcurrentDispatch + 1 {
		o.enqueue(l, uint32(i%8), false, []byte{1}, nil) //nolint:gosec // small
		if i%64 == 0 {
			poll(5*time.Second, func() bool { return waiting() < 8 })
		}
	}
	poll(5*time.Second, func() bool { return waiting() == 0 })
	o.enqueue(l, other, false, []byte{2}, nil)
	limit, done := context.WithTimeout(t.Context(), 5*time.Second)
	defer done()
	select {
	case <-served:
	case <-limit.Done():
		t.Error("the datagram of another stream was dropped")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := l.WaitIdle(ctx); err == nil {
		t.Error("WaitIdle returned while handlers run")
	}
	close(block)
	if err := l.WaitIdle(t.Context()); err != nil {
		t.Error(err)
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
