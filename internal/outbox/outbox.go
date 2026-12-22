// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package outbox tells what a server decided under its lock once the lock
// is released, in the order it was decided. A listener or an event emitter
// may call the server back, so none runs under the server's lock; and two
// goroutines that each tell their own change after the lock could tell them
// in the other order. A [Queue] keeps the order.
package outbox

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/contract"
)

// Queue is an ordered outbox; the zero value is ready.
//
// The server adds a call while it holds the lock its decisions are made
// under ([Queue.Add]) and delivers after it released it ([Queue.Deliver]).
// One goroutine delivers at a time, and what is added meanwhile — by a
// called listener or by another goroutine — is delivered by it.
type Queue struct {
	mu sync.Mutex
	// moved is signalled whenever a call returned or the delivering
	// goroutine stopped; its L is mu, set at the first wait.
	moved      sync.Cond
	pending    []func()
	held       bool
	delivering bool
	// added and done count the calls added and the calls that returned.
	added, done uint64
}

// Add queues call. The caller holds the lock that orders the server's
// decisions.
func (q *Queue) Add(call func()) {
	q.mu.Lock()
	q.pending = append(q.pending, call)
	q.added++
	q.mu.Unlock()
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
// left. While another goroutine delivers, a peer's request — ctx says whose
// the caller is — waits until the calls added before it returned, so its
// response never precedes its event. Any other caller leaves its calls to
// the delivering goroutine and returns: it may be a listener's call back
// into the server from inside that delivery.
//
// A call that panics is done; the calls behind it are delivered by the
// next Deliver.
func (q *Queue) Deliver(ctx context.Context) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.moved.L == nil {
		q.moved.L = &q.mu
	}
	mark, waits := q.added, contract.SubjectOf(ctx).IsPeer()
	for q.delivering && !q.held && waits && q.done < mark {
		q.moved.Wait()
	}
	if q.delivering || q.held {
		return
	}
	q.delivering = true
	defer func() {
		q.delivering = false
		q.moved.Broadcast()
	}()
	for len(q.pending) > 0 {
		next := q.pending[0]
		q.pending[0] = nil
		q.pending = q.pending[1:]
		q.run(next)
	}
}

// run calls next without the queue's lock, which it holds again when it
// returns or panics.
func (q *Queue) run(next func()) {
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.done++
		q.moved.Broadcast()
	}()
	next()
}
