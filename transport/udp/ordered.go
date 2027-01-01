// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package udp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// OrderedHandler handles one datagram of an ordered stream. release hands
// the stream's turn to the next datagram before the handler returns; a
// handler calls it before it waits for something only a later datagram of
// the same stream can bring (the peer's answer to what it just sent).
// Returning releases the turn too; release is idempotent. A handler that
// released its turn no longer counts against the listener's bound of
// concurrent datagrams, so a caller releases only in handlers it bounds itself.
type OrderedHandler func(buf []byte, src *net.UDPAddr, release func())

// OrderKey says how [Listener.ServeOrdered] orders a datagram, read from the
// datagram alone. ok false: it has no order and is handled concurrently.
// barrier true: it belongs to the listener's one barrier stream, and key is
// not looked at. Otherwise key names its stream. transport/message's
// SessionOrderKey is the one of Matter.
type OrderKey func(buf []byte) (key uint32, barrier, ok bool)

// maxOrderedBacklog bounds the datagrams queued behind one key; beyond it
// a datagram is dropped, as the unordered pool drops one when saturated.
//
// A full backlog drops from its longest sub-queue. The stream key is the
// cleartext session id, read before any decryption, so a party on the link
// that floods forged datagrams carrying an active session's id from its
// own address would otherwise fill the stream's backlog and the genuine
// peer's datagrams of that session would be dropped. A source — an
// address, whatever its ports — alone in a stream may fill the whole
// backlog; when it is full, a datagram of a source holding fewer queued
// datagrams than the largest holder takes the place of that holder's
// newest, so the genuine peer keeps at least a 1/(sources+1) share against
// a few flooding addresses. Not held off: a party that forges the peer's
// source address, and a party that changes its source address per datagram
// — addresses cost it nothing on the link, and 256 of them leave the peer
// one place, more none. The shared budget of maxConcurrentDispatch is not
// per source.
const maxOrderedBacklog = 256

// maxBarrierBacklog bounds the datagrams queued in the barrier stream, with
// the displacement of [maxOrderedBacklog]. It is smaller because whoever
// queues here also delays the other streams: a forged group datagram costs
// the node a trial decryption per candidate key before it is dropped.
// BenchmarkGroupDatagramUnopened in bridge measured 6 µs with the keys of an
// ordinary node and 38 µs with the most keys the servers admit, on a laptop
// processor, so a backlog full of them holds a unicast datagram up for 0.4
// to 2.4 ms there and stays below [maxBarrierWait] on a processor a hundred
// times slower. Only keys that all share one group session id, each of them
// a candidate, cost more (BenchmarkDecodeUnopenedDatagram in groups), and
// there [maxBarrierWait] is the bound. It is not smaller because a group
// message is never retransmitted: 64 leave room for a controller that
// addresses 32 groups at once on two interfaces.
const maxBarrierBacklog = 64

// maxBarrierWait bounds how long a datagram waits for the barrier datagrams
// read before it, all of them together and counted from its own read. It
// stays below 300 ms, the active retransmission interval a node announces by
// default (secure/sessionparams DefaultActiveInterval, the same value as
// transport/mrp SessionActiveIntervalDefault), so a wait alone does not make
// the peer send the datagram again. Past it the datagram is handled anyway:
// the order is worth a pause, not a session that stands still behind one
// slow group command. It also bounds how long a barrier datagram is one at
// all: once its handler ran for that long, a datagram read from then on does
// not wait, or a handler that blocks would delay every message until it
// returns.
const maxBarrierWait = 250 * time.Millisecond

// ServeOrdered is [Listener.Serve] for a protocol whose datagrams fall into
// streams that must be handled in arrival order — the messages of one
// Matter session, whose handling matter.js and chip begin in the order their
// socket delivered them, on one event loop. key names a datagram's stream ([OrderKey]). Datagrams of one
// stream are handled one at a time, in the order they were read, each
// starting once its predecessor returned or released its turn.
//
// The barrier stream — Matter's group messages — is ordered in itself the
// same way, and the other streams are ordered behind it: a datagram of
// another stream starts only once every barrier datagram read before it
// returned or released its turn, or [maxBarrierWait] after its own read; it
// does not wait at all behind one that has already run for that long. So
// a read a controller sends right behind a group command sees what the
// command did. It is one-sided: a barrier datagram waits for no other
// stream, whose handlers may themselves be waiting for the peer.
//
// A datagram without a key goes to handler concurrently as [Listener.Serve]
// does and waits for no barrier either. It names no session, so nothing it
// asks for can depend on a group command, and a wait would let a flood of
// malformed datagrams hold the unordered pool's places.
func (l *Listener) ServeOrdered(ctx context.Context, key OrderKey, handler OrderedHandler) error {
	if handler == nil {
		return errors.New("udp: nil handler")
	}
	o := newOrderedDispatch(key, handler)
	l.order = o
	// Whatever still waits for the barrier when the listener stops goes on
	// at once: shutdown does not sit the wait out.
	defer close(o.stopped)
	return l.Serve(ctx, func(buf []byte, src *net.UDPAddr) { handler(buf, src, func() {}) })
}

// orderedTurn is one queued datagram's turn in its stream.
type orderedTurn struct {
	// over closes when the turn ended: the handler returned or released it,
	// or the datagram was displaced from the queue before it ran.
	over chan struct{}
	// before is set, before over closes, on a displaced barrier datagram:
	// the turn ahead of it in the stream, which whoever waited for this one
	// waits for instead. A dropped datagram is no barrier; those before it
	// still are.
	before *orderedTurn
}

// ended reports whether t's turn is over.
func (t *orderedTurn) ended() bool {
	select {
	case <-t.over:
		return true
	default:
		return false
	}
}

type orderedItem struct {
	buf  []byte
	src  *net.UDPAddr
	turn *orderedTurn
	// behind is the newest barrier datagram's turn when this one was read,
	// nil without one to wait for; due is the [clock.Clock.Monotonic]
	// reading at which it stops waiting.
	behind *orderedTurn
	due    time.Duration
}

type orderedQueue struct {
	// barrier marks the barrier stream, the one queue that is not in
	// [orderedDispatch.queues].
	barrier bool
	// current is the turn of the datagram drain took last. In the barrier
	// stream, overdue is the [clock.Clock.Monotonic] reading from which on
	// nobody starts to wait for it, nor for those behind it.
	current *orderedTurn
	overdue time.Duration
	items   []orderedItem
	running bool
	// bySource counts items by source (sourceOf), for the
	// longest-sub-queue drop.
	bySource map[netip.Addr]int
}

// backlog is the most datagrams q queues.
func (q *orderedQueue) backlog() int {
	if q.barrier {
		return maxBarrierBacklog
	}
	return maxOrderedBacklog
}

// budget is the count of datagrams in flight, over all streams, at which q
// takes no further one. The barrier stream has its own backlog's places on
// top: a flood of forged session ids that fills the shared budget must not
// drop the group messages, which nobody sends again.
func (q *orderedQueue) budget() int {
	if q.barrier {
		return maxConcurrentDispatch + maxBarrierBacklog
	}
	return maxConcurrentDispatch
}

// sourceOf is the key of src's sub-queue: its address, whatever the port;
// a nil source (the engine's own call, tests) is one source.
func sourceOf(src *net.UDPAddr) netip.Addr {
	if src == nil {
		return netip.Addr{}
	}
	return src.AddrPort().Addr().Unmap()
}

// orderedDispatch runs one drain goroutine per stream with pending
// datagrams.
type orderedDispatch struct {
	key     OrderKey
	handler OrderedHandler
	// clk times the waits for the barrier. The listener has no clock of its
	// host's, as for its other pauses: a wait that a slow handler causes is
	// one of real time.
	clk clock.Clock
	// stopped closes when the listener stopped serving.
	stopped chan struct{}

	// mu guards the fields below.
	mu     sync.Mutex
	queues map[uint32]*orderedQueue
	// barrier is the barrier stream; last is the turn of its newest
	// datagram, nil when none is known to be running or queued.
	barrier *orderedQueue
	last    *orderedTurn
	// pending counts the datagrams of every stream that are queued or
	// have their turn — one that waits for the barrier is still queued —
	// bounded by [orderedQueue.budget], a second budget beside the
	// unordered pool's semaphore, so at most 2 × [maxConcurrentDispatch] +
	// [maxBarrierBacklog] datagrams are in flight in all. A datagram whose
	// handler released its turn and runs on counts no more: a handler that
	// waits for a peer, or does not come back, would otherwise keep every
	// other stream's datagrams out. Whoever releases a turn bounds those
	// handlers. A stream
	// key is read from the datagram before any session lookup, so a flood
	// of forged session ids would otherwise open one queue, one drain
	// goroutine and up to [maxOrderedBacklog] buffers per id without any
	// overall bound.
	pending int
}

func newOrderedDispatch(key OrderKey, handler OrderedHandler) *orderedDispatch {
	return &orderedDispatch{
		key: key, handler: handler, clk: clock.System{}, stopped: make(chan struct{}),
		queues:  map[uint32]*orderedQueue{},
		barrier: &orderedQueue{barrier: true, bySource: map[netip.Addr]int{}},
	}
}

// enqueue appends a datagram to its stream and starts the stream's drain
// if it is idle. Called on the read goroutine, so the queue holds the
// datagrams in arrival order, and the barrier datagrams a datagram of
// another stream waits for are those read before it.
func (o *orderedDispatch) enqueue(l *Listener, key uint32, barrier bool, buf []byte, src *net.UDPAddr) {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := o.barrier
	if !barrier {
		if q = o.queues[key]; q == nil {
			q = &orderedQueue{bySource: map[netip.Addr]int{}}
			o.queues[key] = q
		}
	}
	from := sourceOf(src)
	if len(q.items) >= q.backlog() && o.displaceLocked(l, q, from) {
		// A place was freed: fall through and queue the datagram.
	} else if len(q.items) >= q.backlog() || o.pending >= q.budget() {
		if !barrier && len(q.items) == 0 && !q.running {
			delete(o.queues, key)
		}
		l.done()
		return
	}
	o.pending++
	// Counted from the queue on, so WaitIdle also covers a datagram
	// queued behind a running one.
	l.inflight.Add(1)
	it := orderedItem{buf: buf, src: src, turn: &orderedTurn{over: make(chan struct{})}}
	if o.last != nil && o.last.ended() {
		o.last = nil
	}
	if barrier {
		o.last = it.turn
	} else if o.last != nil {
		now := o.clk.Monotonic()
		if c := o.barrier.current; c == nil || c.ended() || now < o.barrier.overdue {
			it.behind, it.due = o.last, now+maxBarrierWait
		}
	}
	q.items = append(q.items, it)
	q.bySource[from]++
	if !q.running {
		q.running = true
		go o.drain(l, key, q)
	}
}

// displaceLocked makes room in q's full backlog for a datagram of
// newcomer: it drops the newest queued datagram of the source holding the
// most, freeing its place and its budget — false, and nothing dropped,
// when newcomer holds as many as that source. o.mu is held.
func (o *orderedDispatch) displaceLocked(l *Listener, q *orderedQueue, newcomer netip.Addr) bool {
	var longest netip.Addr
	most := -1
	for src, n := range q.bySource {
		if n > most {
			longest, most = src, n
		}
	}
	if q.bySource[newcomer] >= most {
		return false
	}
	for i := len(q.items) - 1; i >= 0; i-- {
		if sourceOf(q.items[i].src) != longest {
			continue
		}
		if q.barrier {
			o.dropTurnLocked(q, i)
		}
		q.items = slices.Delete(q.items, i, i+1)
		if q.bySource[longest] <= 1 {
			delete(q.bySource, longest)
		} else {
			q.bySource[longest]--
		}
		o.pending--
		l.inflight.Done()
		l.done()
		return true
	}
	return false
}

// dropTurnLocked ends the turn of the barrier stream's i-th queued datagram,
// which is displaced: who waited for it waits for the one ahead of it. o.mu
// is held.
func (o *orderedDispatch) dropTurnLocked(q *orderedQueue, i int) {
	dropped, ahead := q.items[i].turn, q.current
	if i > 0 {
		ahead = q.items[i-1].turn
	}
	dropped.before = ahead
	if o.last == dropped {
		o.last = ahead
	}
	close(dropped.over)
}

// awaitBarrier blocks until the barrier datagrams read before it are over,
// until it is due, or until the listener stopped. The barrier stream runs in
// order, so the newest one's turn ends after those of all before it.
func (o *orderedDispatch) awaitBarrier(it orderedItem) {
	t := it.behind
	for t != nil && t.ended() {
		t = t.before
	}
	if t == nil {
		return
	}
	left := it.due - o.clk.Monotonic()
	if left <= 0 {
		return
	}
	due := o.clk.NewTimer(left)
	defer due.Stop()
	for ; t != nil; t = t.before {
		select {
		case <-t.over:
		case <-due.C():
			return
		case <-o.stopped:
			return
		}
	}
}

// drain hands the stream's datagrams to the handler one at a time, each
// once the barrier lets it pass. Each runs on its own goroutine, so a
// handler that releases its turn and goes on waiting does not hold up the
// stream.
func (o *orderedDispatch) drain(l *Listener, key uint32, q *orderedQueue) {
	for {
		o.mu.Lock()
		if len(q.items) == 0 {
			q.running, q.current = false, nil
			if !q.barrier {
				delete(o.queues, key)
			}
			o.mu.Unlock()
			return
		}
		it := q.items[0]
		q.items[0] = orderedItem{}
		q.items = q.items[1:]
		q.current = it.turn
		if q.barrier {
			q.overdue = o.clk.Monotonic() + maxBarrierWait
		}
		if from := sourceOf(it.src); q.bySource[from] <= 1 {
			delete(q.bySource, from)
		} else {
			q.bySource[from]--
		}
		o.mu.Unlock()

		o.awaitBarrier(it)
		var once sync.Once
		release := func() {
			once.Do(func() {
				o.mu.Lock()
				o.pending--
				o.mu.Unlock()
				close(it.turn.over)
			})
		}
		go func() {
			defer l.inflight.Done()
			defer l.done()
			defer release()
			l.safeDispatch(func(buf []byte, src *net.UDPAddr) { o.handler(buf, src, release) }, it.buf, it.src)
		}()
		<-it.turn.over
	}
}
