// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package outbox tells what an owner decided under its lock once the lock
// is released, in the order it was decided. A listener, an event emitter or
// a connection may call the owner back or take its time, so none runs under
// the owner's lock; and two goroutines that each tell their own change after
// the lock could tell them in the other order. A [Queue] keeps the order. It
// runs the calls on the goroutines that decide them; a callback that must
// not hold those up belongs on a goroutine of its own, internal/serialqueue.
package outbox

import (
	"context"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/internal/observe"
)

// Queue is an ordered outbox; the zero value is ready.
//
// The owner adds a call while it holds the lock its decisions are made
// under ([Queue.Add]) and delivers after it released it ([Queue.Deliver]).
// One goroutine delivers at a time, and what is added meanwhile — by a
// called listener or by another goroutine — is delivered by it. The queue's
// own lock is taken inside the owner's and held for no call.
type Queue struct {
	mu sync.Mutex
	// entries from first on have not begun.
	entries []entry
	first   int
	closed  bool
	// holds counts the holds that run ([Queue.Hold]).
	holds int
	// ports counts the ports that run inside a hold ([Queue.OpenPort]). owed: a call
	// queued during one is not to wait for the hold ([Queue.AddCall]).
	ports int
	owed  bool
	// delivering: a goroutine delivers. idle is closed when it stops, made by
	// a [Queue.Close] that found one.
	delivering bool
	idle       chan struct{}
	// added and done count the calls added and the calls that returned.
	added, done uint64
	waiters     []*waiter
}

// entry is one call, withheld while its batch is.
type entry struct {
	call  Call
	batch *Batch
}

// waiter is an [Queue.Await] of the first mark calls; ready, made for each wait,
// is closed when they returned, or when there is no use in waiting. A call among
// them that queued further ones while it ran raises the mark to cover those.
type waiter struct {
	mark  uint64
	ready chan struct{}
}

// Call is what a queue runs, once.
type Call interface{ Run() }

// Func is a function as a [Call].
type Func func()

// Run calls f.
func (f Func) Run() { f() }

// Batch is a set of calls that keep their places in the queue and wait there
// until [Queue.ReleaseBatch], and every later call behind them. The zero value
// is ready; a batch belongs to one queue.
type Batch struct {
	released bool // guarded by the queue's mu
}

// Add queues call; a closed queue drops it. The caller holds the lock that
// orders the owner's decisions.
func (q *Queue) Add(call func()) { q.AddCall(Func(call), nil, false) }

// AddCall is [Queue.Add] for a call that b withholds; a nil batch, or one that
// is released, withholds nothing. foreign says that the call is not the hold's
// owner's, but another act's: it is not to wait for the port that runs, if one does
// ([Queue.OpenPort]).
func (q *Queue) AddCall(call Call, b *Batch, foreign bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.entries = append(q.entries, entry{call, b})
	q.added++
	if foreign {
		q.oweLocked()
	}
}

// Owe is [Queue.AddCall]'s foreign for a call that is queued already and does more
// from now on. With an empty queue it says nothing.
func (q *Queue) Owe() {
	q.mu.Lock()
	q.oweLocked()
	q.mu.Unlock()
}

// oweLocked notes the debt in the hold of q.mu its call is queued in: the end of a
// delivery that emptied the queue clears the debts, and one noted ahead of its call
// would go with them.
func (q *Queue) oweLocked() {
	if q.ports > 0 && q.first < len(q.entries) {
		q.owed = true
	}
}

// Extends reports whether call is withheld by b with nothing but calls of b
// behind it, so that its owner may still add to what it does without
// overtaking another decision. call is a pointer.
func (q *Queue) Extends(call Call, b *Batch) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if b.released {
		return false
	}
	for i := len(q.entries) - 1; i >= q.first && q.entries[i].batch == b; i-- {
		if q.entries[i].call == call {
			return true
		}
	}
	return false
}

// ReleaseBatch lets the calls of b run; it delivers nothing itself.
func (q *Queue) ReleaseBatch(b *Batch) {
	q.mu.Lock()
	b.released = true
	q.mu.Unlock()
}

// Hold keeps every Deliver from starting until [Queue.Release], for an owner
// whose lock a call may take, while it runs something that may add to the queue
// and deliver on its goroutine: a host's port. Holds nest, and each has its
// Release. A delivery that runs already goes on: it is another goroutine's, which
// has none of the owner's locks, or one the hold was taken inside.
func (q *Queue) Hold() {
	q.mu.Lock()
	q.holds++
	q.mu.Unlock()
}

// Release ends a [Queue.Hold]. It delivers nothing itself: the owner does, once
// it let go of what a call may take.
func (q *Queue) Release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.holds == 0 {
		panic("outbox: a release without its hold")
	}
	q.holds--
}

// OpenPort says that the owner of a [Queue.Hold] is inside a host's port, which may
// take its time, until [Queue.ClosePort]. A call that is not the owner's own
// ([Queue.AddCall]) does not wait for it, and neither does who awaits the queue
// ([Queue.Await]): the next Deliver starts a goroutine that delivers what is
// queued, in order and with none of the owner's locks, while a port runs. Nothing
// else starts it, so what the owner queues itself still runs on the goroutine that
// ends the hold. A call of a queue with ports contains its panics: on that goroutine
// nobody recovers one.
func (q *Queue) OpenPort() {
	q.mu.Lock()
	q.ports++
	if q.holds > 0 {
		q.deliverLocked()
	}
	q.mu.Unlock()
}

// ClosePort ends a [Queue.OpenPort]. The call that runs returns by itself; those
// behind it wait for the hold again.
func (q *Queue) ClosePort() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ports == 0 {
		panic("outbox: the end of a port that does not run")
	}
	q.ports--
}

// Deliver runs the queued calls in order, with no lock held, until none is
// left or the next one is withheld by its [Batch]. While another goroutine
// delivers, it leaves the calls to that one and returns; with await it waits
// until the calls added before it, and what these added while they ran, have
// returned. Only a caller that is certain
// not to run inside a call of the queue awaits — a peer's request, whose
// response must not precede its event, or a reader that takes no more in than
// it hands out; another one may be a listener's call back into the owner, which
// would wait for itself, and one inside a [Queue.Hold] waits for its own.
//
// A call that panics is done, and the calls behind it are delivered: they may
// be another goroutine's, which left them to this one. The first panic is
// raised again at the end.
func (q *Queue) Deliver(await bool) {
	if await {
		q.await(nil)
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.deliverLocked()
}

// Await is [Queue.Deliver] with await, and gives up when ctx ends. It waits for
// a withheld call ahead of it and for a [Queue.Hold] too, but not for a port that
// runs in one: what is queued is then delivered beside the port, the calls of the
// hold's owner included, whichever of them the caller waits for. It waits as well
// for what the calls it waits for add while they run: a server queues the report of a change by a call behind the change.
// The queue cannot tell who added a call, so what another goroutine adds during
// such a call is waited for as well, and under steady changes only ctx bounds the
// wait. A caller that delivers itself delivers until
// nothing is left that may run, the calls added after its own included, and
// looks at ctx only while it waits for another goroutine.
func (q *Queue) Await(ctx context.Context) { q.await(ctx.Done()) }

// await is [Queue.Await] until end is closed; nil never is.
func (q *Queue) await(end <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.done >= q.added {
		return
	}
	// Known before it delivers: what it runs itself may add calls too, and
	// leave them behind a withheld one.
	w := &waiter{mark: q.added}
	q.waiters = append(q.waiters, w)
	defer func() { q.waiters = slices.DeleteFunc(q.waiters, func(o *waiter) bool { return o == w }) }()
	for {
		q.deliverLocked()
		if q.done >= w.mark || q.closed {
			return
		}
		ready := make(chan struct{})
		w.ready = ready
		q.mu.Unlock()
		select {
		case <-ready:
			q.mu.Lock()
		case <-end:
			q.mu.Lock()
			return
		}
	}
}

// deliverLocked runs what may run unless another goroutine does; the caller
// holds q.mu, which is released for each call. Inside a hold it runs nothing
// itself, and starts the goroutine a port in it is owed ([Queue.OpenPort]).
func (q *Queue) deliverLocked() {
	switch {
	case q.delivering:
	case q.holds == 0:
		q.delivering = true
		q.runLocked(func() bool { return true })
	case q.ports > 0 && (q.owed || len(q.waiters) > 0) && q.readyLocked():
		q.delivering = true
		// Nothing above the goroutine recovers a call's panic.
		go observe.Contain(nil, "matter.outbox.panic", "port", func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.runLocked(func() bool { return q.holds == 0 || q.ports > 0 })
		})
	}
}

// readyLocked reports whether the next call may run; the caller holds q.mu.
func (q *Queue) readyLocked() bool {
	if q.first == len(q.entries) {
		return false
	}
	b := q.entries[q.first].batch
	return b == nil || b.released
}

// runLocked runs what may run while more says so; the caller holds q.mu and has set
// q.delivering.
func (q *Queue) runLocked(more func() bool) {
	defer func() {
		if q.first == len(q.entries) {
			q.owed = false
		}
		q.delivering = false
		if q.idle != nil {
			close(q.idle)
			q.idle = nil
		}
	}()
	var panicked any
	for q.readyLocked() && more() {
		next := q.entries[q.first]
		q.entries[q.first] = entry{}
		q.first++
		q.reclaimLocked()
		if p := q.run(next.call); p != nil && panicked == nil {
			panicked = p
		}
	}
	if panicked != nil {
		panic(panicked)
	}
}

// reclaimLocked gives the places of the calls that have begun back once they are
// more than half of the entries, so that a queue that is never empty does not grow
// with every call it ever had. Each move is paid for by as many calls run. The
// caller holds q.mu.
func (q *Queue) reclaimLocked() {
	if 2*q.first <= len(q.entries) {
		return
	}
	left := copy(q.entries, q.entries[q.first:])
	clear(q.entries[left:])
	q.entries, q.first = q.entries[:left], 0
}

// wakeLocked ends the waits for the first done calls; the caller holds q.mu.
func (q *Queue) wakeLocked(done uint64) {
	for _, w := range q.waiters {
		if w.mark <= done && w.ready != nil {
			close(w.ready)
			w.ready = nil
		}
	}
}

// Close drops the calls that have not begun and every later one: once it
// returned, none begins. The channel it returns is closed when the call in
// progress has returned; receive from it without the owner's lock, and not
// from a call of the queue. Close may run under the owner's lock.
func (q *Queue) Close() (idle <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed, q.entries, q.first = true, nil, 0
	q.wakeLocked(q.added)
	if !q.delivering {
		none := make(chan struct{})
		close(none)
		return none
	}
	if q.idle == nil {
		q.idle = make(chan struct{})
	}
	return q.idle
}

// run calls next without the queue's lock, which it holds again when it
// returns, and returns what next panicked with, nil for nothing.
func (q *Queue) run(next Call) (panicked any) {
	added := q.added
	q.mu.Unlock()
	defer func() {
		panicked = recover()
		q.mu.Lock()
		q.done++
		if q.added > added {
			for _, w := range q.waiters {
				if w.mark >= q.done { // next is among its calls
					w.mark = q.added
				}
			}
		}
		q.wakeLocked(q.done)
	}()
	next.Run()
	return nil
}
