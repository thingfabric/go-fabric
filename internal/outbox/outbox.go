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

import "sync"

// Queue is an ordered outbox; the zero value is ready.
//
// The owner adds a call while it holds the lock its decisions are made
// under ([Queue.Add]) and delivers after it released it ([Queue.Deliver]).
// One goroutine delivers at a time, and what is added meanwhile — by a
// called listener or by another goroutine — is delivered by it. The queue's
// own lock is taken inside the owner's and held for no call.
type Queue struct {
	mu sync.Mutex
	// moved is signalled whenever a call returned or the delivering
	// goroutine stopped; its L is mu, set at the first wait.
	moved   sync.Cond
	pending []func()
	held    bool
	closed  bool
	// delivering is open while a goroutine delivers, nil otherwise.
	delivering chan struct{}
	// added and done count the calls added and the calls that returned.
	added, done uint64
}

// Add queues call; a closed queue drops it. The caller holds the lock that
// orders the owner's decisions.
func (q *Queue) Add(call func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.pending = append(q.pending, call)
		q.added++
	}
}

// Hold makes every Deliver leave the queue as it is until [Queue.Release]:
// for a command that must not have a listener wait on it.
func (q *Queue) Hold() { q.set(true) }

// Release ends a [Queue.Hold]; it delivers nothing itself.
func (q *Queue) Release() { q.set(false) }

func (q *Queue) set(held bool) {
	q.mu.Lock()
	q.held = held
	q.mu.Unlock()
}

// Deliver runs the queued calls in order, with no lock held, until none is
// left. While another goroutine delivers, it leaves the calls to that one
// and returns; with await it waits until the calls added before it have
// returned. Only a caller that is certain not to run inside a call of the
// queue awaits — a peer's request, whose response must not precede its
// event, or a reader that takes no more in than it hands out; another one
// may be a listener's call back into the owner, which would wait for itself.
//
// A call that panics is done, and the calls behind it are delivered: they may
// be another goroutine's, which left them to this one. The first panic is
// raised again at the end.
func (q *Queue) Deliver(await bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.moved.L == nil {
		q.moved.L = &q.mu
	}
	for mark := q.added; await && q.delivering != nil && !q.held && !q.closed && q.done < mark; {
		q.moved.Wait()
	}
	if q.delivering != nil || q.held {
		return
	}
	delivering := make(chan struct{})
	q.delivering = delivering
	defer func() {
		q.delivering = nil
		close(delivering)
		q.moved.Broadcast()
	}()
	var first any
	for len(q.pending) > 0 {
		next := q.pending[0]
		q.pending[0] = nil
		q.pending = q.pending[1:]
		if p := q.run(next); p != nil && first == nil {
			first = p
		}
	}
	if first != nil {
		panic(first)
	}
}

// Close drops the calls that have not begun and every later one: once it
// returned, none begins. The channel it returns is closed when the call in
// progress has returned; receive from it without the owner's lock, and not
// from a call of the queue. Close may run under the owner's lock.
func (q *Queue) Close() (idle <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed, q.pending = true, nil
	if q.moved.L != nil {
		q.moved.Broadcast()
	}
	if q.delivering != nil {
		return q.delivering
	}
	none := make(chan struct{})
	close(none)
	return none
}

// run calls next without the queue's lock, which it holds again when it
// returns, and returns what next panicked with, nil for nothing.
func (q *Queue) run(next func()) (panicked any) {
	q.mu.Unlock()
	defer func() {
		panicked = recover()
		q.mu.Lock()
		q.done++
		q.moved.Broadcast()
	}()
	next()
	return nil
}
