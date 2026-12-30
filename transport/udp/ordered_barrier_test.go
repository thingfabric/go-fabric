// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

// The barrier stream of [Listener.ServeOrdered]. The tests hand datagrams to
// the dispatch as the read loop does, in a synctest bubble: its clock is the
// bubble's, so a wait takes no real time and "nothing happens" is a state
// (synctest.Wait), not a pause.

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/internal/memnet"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// barrierRig is a dispatch whose handlers stay in until the test lets them go.
type barrierRig struct {
	t *testing.T
	l *Listener
	o *orderedDispatch

	mu      sync.Mutex
	started []string
	at      map[string]time.Duration
	gates   map[string]chan struct{}
	release map[string]func()
	begun   time.Time
}

// newBarrierRig is a rig whose datagrams named in held block in the handler
// until [barrierRig.finish].
func newBarrierRig(t *testing.T, held ...string) *barrierRig {
	t.Helper()
	r := &barrierRig{t: t, l: &Listener{}, at: map[string]time.Duration{}, gates: map[string]chan struct{}{}, release: map[string]func(){}, begun: time.Now()}
	for _, name := range held {
		r.gates[name] = make(chan struct{})
	}
	r.o = newOrderedDispatch(keyOf, func(buf []byte, _ *net.UDPAddr, release func()) {
		name := string(buf[1:])
		r.mu.Lock()
		r.started = append(r.started, name)
		r.at[name] = time.Since(r.begun)
		r.release[name] = release
		gate := r.gates[name]
		r.mu.Unlock()
		if gate != nil {
			<-gate
		}
	})
	return r
}

// read hands one datagram over as the read loop does: stream's first byte,
// then its name.
func (r *barrierRig) read(stream byte, name string, src *net.UDPAddr) {
	r.t.Helper()
	buf := append([]byte{stream}, name...)
	key, barrier, ok := keyOf(buf)
	if !ok {
		r.t.Fatalf("datagram %q has no key", name)
	}
	r.o.enqueue(r.l, key, barrier, buf, src)
}

func (r *barrierRig) finish(name string) { close(r.gates[name]) }

// expect fails unless exactly the datagrams want started, in that order.
func (r *barrierRig) expect(when string, want ...string) {
	r.t.Helper()
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.started, want) {
		r.t.Fatalf("%s: handled %q, want %q", when, r.started, want)
	}
}

// idle fails unless every datagram is accounted for once the handlers ended.
func (r *barrierRig) idle() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Minute)
	defer cancel()
	if err := r.l.WaitIdle(ctx); err != nil {
		r.t.Fatalf("WaitIdle: %v", err)
	}
	synctest.Wait()
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	if r.o.pending != 0 || len(r.o.queues) != 0 || r.o.barrier.running || len(r.o.barrier.bySource) != 0 {
		r.t.Fatalf("left behind: pending %d, %d queues, barrier stream %+v", r.o.pending, len(r.o.queues), r.o.barrier)
	}
}

// A datagram of any other stream read behind a barrier datagram starts when
// that one's handler returned.
func TestBarrierHoldsLaterDatagrams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "group")
		r.read(barrierByte, "group", nil)
		r.read(1, "read", nil)
		r.read(1, "next", nil)
		r.expect("while the group handler runs", "group")
		time.Sleep(maxBarrierWait / 2)
		r.expect("still running", "group")
		r.finish("group")
		r.expect("after it returned", "group", "read", "next")
		r.idle()
	})
}

// Barrier datagrams run singly and in the order they were read, whatever key
// the key function gives them, and a datagram read behind several waits for
// all of them.
func TestBarrierDatagramsInOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "first", "second")
		r.o.enqueue(r.l, 7, true, []byte("\xFFfirst"), nil)
		r.o.enqueue(r.l, 8, true, []byte("\xFFsecond"), nil)
		r.read(1, "read", nil)
		r.expect("first runs", "first")
		r.finish("first")
		r.expect("second runs", "first", "second")
		r.finish("second")
		r.expect("both over", "first", "second", "read")
		r.idle()
	})
}

// A barrier datagram waits for no other stream, and a datagram read before
// it does not wait for it.
func TestBarrierDoesNotWaitForEarlierDatagrams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "slow", "group")
		r.read(1, "slow", nil)
		r.read(1, "earlier", nil)
		r.expect("slow runs", "slow")
		r.read(barrierByte, "group", nil)
		r.expect("the group datagram beside it", "slow", "group")
		r.finish("slow")
		r.expect("read before the group datagram", "slow", "group", "earlier")
		r.finish("group")
		r.idle()
	})
}

// The wait is bounded, counted from the datagram's read, over all barrier
// datagrams together, and the bound stays below the interval after which a
// peer sends a message again by default.
func TestBarrierWaitIsBounded(t *testing.T) {
	t.Parallel()
	if maxBarrierWait >= sessionparams.DefaultActiveInterval || maxBarrierWait >= mrp.SessionActiveIntervalDefault {
		t.Fatalf("maxBarrierWait %v is not below the default active intervals %v and %v", maxBarrierWait, sessionparams.DefaultActiveInterval, mrp.SessionActiveIntervalDefault)
	}
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "one", "two", "three")
		for _, name := range []string{"one", "two", "three"} {
			r.read(barrierByte, name, nil)
		}
		r.read(1, "read", nil)
		r.read(1, "same read time", nil)
		time.Sleep(100 * time.Millisecond)
		r.finish("one")
		r.read(1, "later", nil)
		time.Sleep(100 * time.Millisecond)
		r.finish("two")
		r.expect("before the bound", "one", "two", "three")
		time.Sleep(time.Second)
		r.expect("past it", "one", "two", "three", "read", "same read time", "later")
		for name, want := range map[string]time.Duration{
			"read": maxBarrierWait, "same read time": maxBarrierWait, "later": 100*time.Millisecond + maxBarrierWait,
		} {
			if got := r.at[name]; got != want {
				t.Errorf("%q started at %v, want %v", name, got, want)
			}
		}
		r.finish("three")
		r.idle()
	})
}

// A barrier handler that blocks delays what is read while it is young, once:
// a datagram read after it ran for the bound does not wait, behind it or
// behind those queued after it, and the next handler is a barrier again.
func TestBlockedBarrierHandlerIsNoBarrierForLong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "stuck", "next")
		r.read(barrierByte, "stuck", nil)
		r.read(barrierByte, "next", nil)
		r.expect("stuck runs", "stuck")
		time.Sleep(maxBarrierWait)
		r.read(1, "read", nil)
		r.expect("behind the blocked handler", "stuck", "read")
		r.finish("stuck")
		r.expect("next runs", "stuck", "read", "next")
		r.read(1, "again", nil)
		r.expect("behind the next one", "stuck", "read", "next")
		r.finish("next")
		r.expect("all over", "stuck", "read", "next", "again")
		r.idle()
	})
}

// A barrier handler that releases its turn lets the datagrams behind it go,
// those of its own stream too.
func TestBarrierEndsWithTheReleasedTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "group", "second")
		r.read(barrierByte, "group", nil)
		r.read(1, "read", nil)
		r.read(barrierByte, "second", nil)
		r.expect("while the turn is held", "group")
		r.release["group"]()
		synctest.Wait()
		r.mu.Lock()
		got := slices.Sorted(slices.Values(r.started))
		r.mu.Unlock()
		if !slices.Equal(got, []string{"group", "read", "second"}) {
			t.Fatalf("after the release: handled %q", got)
		}
		r.finish("group")
		r.finish("second")
		r.idle()
	})
}

// The barrier stream's backlog is bounded on its own: a flood from one
// source fills it and no more, a datagram of another source still finds a
// place, and a displaced datagram is no barrier — what waited for it waits
// for those that stay ahead of it.
func TestBarrierBacklogAndDisplacement(t *testing.T) {
	t.Parallel()
	flooder := &net.UDPAddr{IP: net.ParseIP("fe80::bad"), Port: 5540}
	peer := &net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: 5540}
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "running", "flood")
		r.read(barrierByte, "running", flooder)
		synctest.Wait()
		for range maxBarrierBacklog + 100 {
			r.read(barrierByte, "flood", flooder)
		}
		r.o.mu.Lock()
		queued, last := len(r.o.barrier.items), r.o.last
		newest := r.o.barrier.items[queued-1].turn
		r.o.mu.Unlock()
		if queued != maxBarrierBacklog {
			t.Fatalf("queued %d, want %d", queued, maxBarrierBacklog)
		}
		if last != newest {
			t.Fatal("a datagram dropped at a full backlog became the barrier")
		}
		// Behind the flood's newest, which the peer's then displaces.
		r.read(1, "read", nil)
		r.read(barrierByte, "genuine", peer)
		r.o.mu.Lock()
		queued = len(r.o.barrier.items)
		ahead := r.o.barrier.items[queued-2].turn
		r.o.mu.Unlock()
		if queued != maxBarrierBacklog || !newest.ended() || newest.before != ahead {
			t.Fatalf("queued %d, displaced turn ended %v, followed by the one ahead %v", queued, newest.ended(), newest.before == ahead)
		}
		r.expect("the ones ahead still hold it", "running")
		r.finish("running")
		r.finish("flood")
		synctest.Wait()
		r.mu.Lock()
		read, genuine, floods := slices.Index(r.started, "read"), slices.Index(r.started, "genuine"), 0
		for i, name := range r.started {
			if name == "flood" {
				floods++
				if i > read {
					t.Errorf("flood datagram handled at %d, after the read at %d", i, read)
				}
			}
		}
		r.mu.Unlock()
		if read < 0 || genuine < 0 || floods != maxBarrierBacklog-1 {
			t.Fatalf("read at %d, the peer's at %d, %d of the flood handled; want %d", read, genuine, floods, maxBarrierBacklog-1)
		}
		r.idle()
	})
}

// A displaced barrier datagram with nothing left ahead of it leaves no
// barrier: the datagram behind it starts at the displacement.
func TestDisplacedBarrierDatagramLeavesNoBarrier(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t)
		ahead := &orderedTurn{over: make(chan struct{})}
		dropped := &orderedTurn{over: make(chan struct{})}
		r.o.barrier.current = ahead
		r.o.barrier.items = []orderedItem{{turn: dropped}}
		r.o.last = dropped
		r.read(1, "read", nil)
		r.expect("queued behind it")
		close(ahead.over)
		r.expect("the one ahead alone does not end it")
		r.o.mu.Lock()
		r.o.dropTurnLocked(r.o.barrier, 0)
		r.o.barrier.items, r.o.barrier.current = nil, nil
		r.o.mu.Unlock()
		r.expect("displaced", "read")
		if waited := r.at["read"]; waited != 0 {
			t.Errorf("waited %v for a dropped datagram", waited)
		}
		r.idle()
	})
}

// A flood of forged session ids that fills the shared budget leaves the
// barrier stream its places, and the datagrams that wait for the barrier
// count in the budget and for WaitIdle.
func TestBarrierHasPlacesBesideTheBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "running")
		r.read(barrierByte, "running", nil)
		for i := range maxConcurrentDispatch + 500 {
			r.o.enqueue(r.l, uint32(i+1), false, []byte("\x01forged"), nil)
		}
		r.expect("all of them wait", "running")
		r.read(barrierByte, "genuine", nil)
		r.o.mu.Lock()
		pending := r.o.pending
		r.o.mu.Unlock()
		if want := maxConcurrentDispatch + 1; pending != want {
			t.Fatalf("pending %d, want %d: the budget full and the group datagram beside it", pending, want)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if err := r.l.WaitIdle(ctx); err == nil {
			t.Fatal("WaitIdle returned while datagrams wait for the barrier")
		}
		r.finish("running")
		r.idle()
		if !slices.Contains(r.started, "genuine") {
			t.Fatal("the group datagram was dropped at a full budget")
		}
	})
}

// The stop of the listener ends a wait at once, the barrier's handler still
// running: shutdown waits for that handler alone.
func TestStopEndsTheBarrierWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newBarrierRig(t, "group")
		r.read(barrierByte, "group", nil)
		r.read(1, "read", nil)
		r.expect("while serving", "group")
		time.Sleep(10 * time.Millisecond)
		close(r.o.stopped)
		r.expect("stopped", "group", "read")
		if waited := r.at["read"]; waited != 10*time.Millisecond {
			t.Errorf("the wait ended after %v, want 10ms", waited)
		}
		r.finish("group")
		r.idle()
	})
}

// serveInBubble serves key'd datagrams on an in-memory socket of the bubble
// and returns the socket's listener, a peer's send and the end of Serve.
func serveInBubble(t *testing.T, ctx context.Context, handler OrderedHandler) (l *Listener, send func(string), served <-chan error) { //nolint:revive // t first, as every helper here
	t.Helper()
	n := memnet.New(memnet.Options{})
	open := func() *memnet.Conn {
		c, err := n.Listen(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	at, peer := open(), open()
	t.Cleanup(func() { _ = peer.Close() })
	l = NewFromConn(at)
	end := make(chan error, 1)
	go func() { end <- l.ServeOrdered(ctx, keyOf, handler) }()
	return l, func(s string) {
		if _, err := peer.WriteToUDP([]byte(s), at.UDPAddr()); err != nil {
			t.Fatal(err)
		}
	}, end
}

// The same through Serve: its context's end lets the waiting datagram go.
func TestServeOrderedStopsDuringABarrierWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		begun, finish, read := time.Now(), make(chan struct{}), make(chan time.Duration, 1)
		l, send, served := serveInBubble(t, ctx, func(buf []byte, _ *net.UDPAddr, _ func()) {
			if buf[0] == barrierByte {
				<-finish
				return
			}
			read <- time.Since(begun)
		})
		send("\xFFgroup")
		send("\x01read")
		synctest.Wait()
		cancel()
		if err := <-served; err != nil {
			t.Fatal(err)
		}
		if waited := <-read; waited != 0 {
			t.Errorf("the datagram waited %v after the stop", waited)
		}
		close(finish)
		if err := l.WaitIdle(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

// A datagram without a key waits for no barrier.
func TestUnkeyedDatagramWaitsForNoBarrier(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		begun, finish, plain := time.Now(), make(chan struct{}), make(chan time.Duration, 1)
		_, send, served := serveInBubble(t, ctx, func(buf []byte, _ *net.UDPAddr, _ func()) {
			if buf[0] == barrierByte {
				<-finish
				return
			}
			plain <- time.Since(begun)
		})
		send("\xFFgroup")
		send("\x00plain")
		if waited := <-plain; waited != 0 {
			t.Errorf("a datagram without a key waited %v for the barrier", waited)
		}
		close(finish)
		cancel()
		<-served
	})
}
