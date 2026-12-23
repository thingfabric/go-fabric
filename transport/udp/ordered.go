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
)

// OrderedHandler handles one datagram of an ordered stream. release hands
// the stream's turn to the next datagram before the handler returns; a
// handler calls it before it waits for something only a later datagram of
// the same stream can bring (the peer's answer to what it just sent).
// Returning releases the turn too; release is idempotent.
type OrderedHandler func(buf []byte, src *net.UDPAddr, release func())

// maxOrderedBacklog bounds the datagrams queued behind one key; beyond it
// a datagram is dropped, as the unordered pool drops one when saturated.
//
// A full backlog drops from its longest sub-queue (review II,
// R2-P6-bound-0211). The stream key is the cleartext session id, read
// before any decryption, so a party on the link that floods forged
// datagrams carrying an active session's id from its own address would
// otherwise fill the stream's backlog and the genuine peer's datagrams of
// that session would be dropped. A source — an address, whatever its
// ports — alone in a stream may fill the whole backlog; when it is full, a
// datagram of a source holding fewer queued datagrams than the largest
// holder takes the place of that holder's newest, so the genuine peer
// keeps at least a 1/(sources+1) share against a few flooding addresses.
// Not held off: a party that forges the peer's source address, and a
// party that changes its source address per datagram — addresses cost it
// nothing on the link, and 256 of them leave the peer one place, more
// none. The shared budget of maxConcurrentDispatch is not per source.
const maxOrderedBacklog = 256

// ServeOrdered is [Listener.Serve] for a protocol whose datagrams fall into
// streams that must be handled in arrival order — the messages of one
// Matter session, which matter.js and chip handle in order on their single
// event loop. key names a datagram's stream; a datagram without one goes to
// handler concurrently as [Listener.Serve] does. Datagrams of one stream are
// handled one at a time, in the order they were read, each starting once
// its predecessor returned or released its turn.
func (l *Listener) ServeOrdered(ctx context.Context, key func(buf []byte) (uint32, bool), handler OrderedHandler) error {
	if handler == nil {
		return errors.New("udp: nil handler")
	}
	l.order = &orderedDispatch{key: key, handler: handler, queues: map[uint32]*orderedQueue{}}
	return l.Serve(ctx, func(buf []byte, src *net.UDPAddr) { handler(buf, src, func() {}) })
}

type orderedItem struct {
	buf []byte
	src *net.UDPAddr
}

type orderedQueue struct {
	items   []orderedItem
	running bool
	// bySource counts items by source (sourceOf), for the
	// longest-sub-queue drop.
	bySource map[netip.Addr]int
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
	key     func(buf []byte) (uint32, bool)
	handler OrderedHandler

	// mu guards pending and queues.
	mu     sync.Mutex
	queues map[uint32]*orderedQueue
	// pending counts the datagrams of every stream that are queued or
	// being handled, bounded by [maxConcurrentDispatch] of its own — a
	// second budget beside the unordered pool's semaphore, so at most
	// 2 × [maxConcurrentDispatch] datagrams are in flight in all. A stream
	// key is read from the datagram before any session lookup, so a flood
	// of forged session ids would otherwise open one queue, one drain
	// goroutine and up to [maxOrderedBacklog] buffers per id without any
	// overall bound.
	pending int
}

// enqueue appends a datagram to its stream and starts the stream's drain
// if it is idle. Called on the read goroutine, so the queue holds the
// datagrams in arrival order.
func (o *orderedDispatch) enqueue(l *Listener, key uint32, buf []byte, src *net.UDPAddr) {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := o.queues[key]
	if q == nil {
		q = &orderedQueue{bySource: map[netip.Addr]int{}}
		o.queues[key] = q
	}
	from := sourceOf(src)
	if len(q.items) >= maxOrderedBacklog && o.displaceLocked(l, q, from) {
		// A place was freed: fall through and queue the datagram.
	} else if len(q.items) >= maxOrderedBacklog || o.pending >= maxConcurrentDispatch {
		if len(q.items) == 0 && !q.running {
			delete(o.queues, key)
		}
		l.done()
		return
	}
	o.pending++
	// Counted from the queue on, so WaitIdle also covers a datagram
	// queued behind a running one.
	l.inflight.Add(1)
	q.items = append(q.items, orderedItem{buf: buf, src: src})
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

// drain hands the stream's datagrams to the handler one at a time. Each
// runs on its own goroutine, so a handler that releases its turn and goes
// on waiting does not hold up the stream.
func (o *orderedDispatch) drain(l *Listener, key uint32, q *orderedQueue) {
	for {
		o.mu.Lock()
		if len(q.items) == 0 {
			q.running = false
			delete(o.queues, key)
			o.mu.Unlock()
			return
		}
		it := q.items[0]
		q.items[0] = orderedItem{}
		q.items = q.items[1:]
		if from := sourceOf(it.src); q.bySource[from] <= 1 {
			delete(q.bySource, from)
		} else {
			q.bySource[from]--
		}
		o.mu.Unlock()

		turn := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(turn) }) }
		go func() {
			defer l.inflight.Done()
			defer l.done()
			defer func() {
				o.mu.Lock()
				o.pending--
				o.mu.Unlock()
			}()
			defer release()
			l.safeDispatch(func(buf []byte, src *net.UDPAddr) { o.handler(buf, src, release) }, it.buf, it.src)
		}()
		<-turn
	}
}
