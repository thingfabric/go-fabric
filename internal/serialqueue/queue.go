// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package serialqueue is the serial callback goroutine of the facade's
// `…Async` callbacks: a device's (device) and the node's own (node's
// OnDiagnosticEventAsync). One type, so both follow one rule.
package serialqueue

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/observe"
)

// Queue is a serial goroutine: the `…Async` callbacks run on it, one
// after the other, in the order they were enqueued. Its owner (ADR 0026
// principle 5) starts it and stops it, and the [Drain] [Queue.Stop] returns
// says when every queued callback ran. Neither waits, so an owner may do both
// under its lock. Enqueue never blocks the goroutine that enqueues; a
// callback handed to a queue that is not running is dropped. The queue
// holds at most [Bound] callbacks that have not started: past it the
// oldest of them is dropped and counted ([Queue.Dropped]) and the first
// drop since the queue last ran empty is logged at warn
// (`matter.callbacks.dropped`); when the queue runs empty again the
// episode's count and the queue's total are logged at warn
// (`matter.callbacks.overflow_ended`), so a host callback slower than the events
// behind it costs those events, not unbounded memory. A callback queued
// with [Queue.EnqueueExempt] is never dropped and not counted against
// [Bound]; its caller bounds how many it queues. A callback
// must not wait for the stop of its own queue: that waits for the callback.
//
// A callback takes a context with the values of the one it was queued with.
// It ends when the context of the Stop that follows does, before the callback
// ran: that Stop's caller waits no longer, and a callback that honours its
// context returns.
type Queue struct {
	// mu guards every field below; cond waits on mu.
	mu    sync.Mutex
	cond  *sync.Cond
	items []item
	// exempt is the number of items queued with EnqueueExempt.
	exempt  int
	dropped uint64 // callbacks dropped at the bound, over the queue's life
	// overflowing is set by a drop and cleared when the queue runs empty:
	// one warning per episode, not one per dropped callback.
	overflowing bool
	// episodeBase is dropped when the current overflow episode began.
	episodeBase uint64
	// log is the queue's logger; nil logs through slog.Default().
	log *slog.Logger
	// onPanic is [Queue.OnPanic]'s fn.
	onPanic func()
	// running is set between Start and Stop; a goroutine runs (alive) from a
	// Start until the queue ran empty after a Stop, so a Start during a drain
	// goes on with the one there is.
	running, alive bool
	// busy: a callback runs.
	busy bool
	// span is what the callbacks queued since the last Start share.
	span *span
	// drained is closed once every callback queued before the last Stop ran;
	// nil before the first.
	drained chan struct{}
	// group, when set, is the in-flight group a callback counts in from
	// its Enqueue until it returned (internal/inflight DeviceCallbacks).
	group func() *inflight.Group
}

// span is one run of a queue, from a Start to the next Stop: the lifetime of its
// callbacks' contexts.
type span struct {
	ctx    context.Context //nolint:containedctx // the lifetime of the callbacks, not a request's
	cancel context.CancelFunc
}

// item is one queued callback and the group it is counted in; an exempt
// one is never dropped at the bound. One with drained marks the place a Stop
// took in the order.
type item struct {
	ctx     context.Context //nolint:containedctx // the callback's own, handed to it
	fn      func(ctx context.Context)
	g       *inflight.Group
	exempt  bool
	drained func()
}

// callbackContext is the context of one callback: the values of the context it
// was queued with, the lifetime of its span.
type callbackContext struct {
	context.Context
	values context.Context //nolint:containedctx // for its values alone
}

// Value is the queued context's value.
func (c callbackContext) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v
	}
	return c.Context.Value(key)
}

// CountIn makes every callback enqueued from now on count as work of the
// group group returns at its Enqueue, until it returned: a fabrictest
// site does not move its clock while a host callback waits or runs.
// group may return nil (no group: nothing is counted).
func (q *Queue) CountIn(group func() *inflight.Group) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.group = group
}

// Bound is the number of queued callbacks that have not started a queue
// holds; the one running and the exempt ones ([Queue.EnqueueExempt]) are
// not counted.
const Bound = 1024

// New returns a queue that is not running.
func New() *Queue {
	q := &Queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Enqueue queues fn, which takes ctx's values; a no-op for nil or while the
// queue does not run. Past [Bound] the oldest queued callback that is not exempt
// is dropped.
func (q *Queue) Enqueue(ctx context.Context, fn func(ctx context.Context)) { q.enqueue(ctx, fn, false) }

// EnqueueExempt queues fn as [Queue.Enqueue] does, but exempt from the
// drop rule: it is never dropped and does not count against [Bound], so
// it runs in its place in the order while the queue runs (a no-op for nil
// or while the queue does not run). The queue does not bound the exempt
// callbacks; the caller does. The node queues its rare events, as long as few
// of them wait ([Queue.Exempt]), and its owed fabric events'
// ObserveAsync hooks and their acknowledgements with it at start and at a
// run-time rollback — at most one call per owed event and async fabric
// hook plus one acknowledgement per owed event, the few rollbacks the
// store owes, and the fabric hooks queued while those run.
func (q *Queue) EnqueueExempt(ctx context.Context, fn func(ctx context.Context)) {
	q.enqueue(ctx, fn, true)
}

func (q *Queue) enqueue(ctx context.Context, fn func(ctx context.Context), exempt bool) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.running {
		return
	}
	it := item{ctx: callbackContext{Context: q.span.ctx, values: ctx}, fn: fn, exempt: exempt}
	if q.group != nil {
		it.g = q.group()
		it.g.Enter(inflight.DeviceCallbacks)
	}
	if !exempt && len(q.items)-q.exempt >= Bound {
		q.dropOldestLocked()
	}
	if exempt {
		q.exempt++
	}
	q.items = append(q.items, it)
	q.cond.Signal()
}

// dropOldestLocked drops the oldest queued callback that is not exempt,
// counts it and logs the first drop of an episode; q.mu is held and at
// least one such callback is queued.
func (q *Queue) dropOldestLocked() {
	i := slices.IndexFunc(q.items, func(it item) bool { return !it.exempt })
	old := q.items[i]
	if i == 0 {
		// The common case, no exempt callback ahead: no copy.
		q.items[0] = item{}
		q.items = q.items[1:]
	} else {
		q.items = slices.Delete(q.items, i, i+1)
	}
	q.dropped++
	old.g.Leave(inflight.DeviceCallbacks)
	if !q.overflowing {
		q.overflowing = true
		q.episodeBase = q.dropped - 1
		q.logger().Warn("matter.callbacks.dropped",
			slog.Int("max", Bound),
			slog.Uint64("dropped", q.dropped))
	}
}

// SetLogger sets the logger of the queue's warnings; nil logs through
// slog.Default().
func (q *Queue) SetLogger(l *slog.Logger) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.log = l
}

// OnPanic sets fn to run once per callback that panicked: the owner counts
// it. nil runs none.
func (q *Queue) OnPanic(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.onPanic = fn
}

func (q *Queue) logger() *slog.Logger {
	if q.log != nil {
		return q.log
	}
	return slog.Default()
}

// Len is the number of queued callbacks that have not started.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// Exempt is the number of queued callbacks that are exempt from the drop rule and
// have not started.
func (q *Queue) Exempt() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.exempt
}

// Dropped is the number of callbacks dropped at [Bound] since New.
func (q *Queue) Dropped() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}

// Start runs the queue's goroutine; a no-op while the queue runs. What a Stop left
// to drain runs first.
func (q *Queue) Start() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.running {
		return
	}
	q.running = true
	sp := &span{}
	sp.ctx, sp.cancel = context.WithCancel(context.Background())
	q.span = sp
	if !q.alive {
		q.alive = true
		go q.run()
	}
}

// Drain is what stopped queues still have to run: a channel for each, closed once
// it ran the last callback queued before its [Queue.Stop].
type Drain []<-chan struct{}

// Wait waits for every queue of d until ctx ends, which is the error. Queues that
// ran all they had are nothing to wait for, whatever ctx says.
func (d Drain) Wait(ctx context.Context) error {
	for _, drained := range d {
		select {
		case <-drained:
			continue
		default:
		}
		select {
		case <-drained:
		case <-ctx.Done():
			return fmt.Errorf("callbacks still run: %w", ctx.Err())
		}
	}
	return nil
}

// Stop takes no further callback and returns, at once, the callbacks queued before
// it to wait for. When ctx ends before they ran, their contexts end. A Stop of a
// queue that does not run returns what the last one did.
func (q *Queue) Stop(ctx context.Context) Drain {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.running {
		if q.drained == nil {
			q.drained = make(chan struct{})
			close(q.drained)
		}
		return Drain{q.drained}
	}
	q.running = false
	done, sp := make(chan struct{}), q.span
	q.drained = done
	if len(q.items) == 0 && !q.busy {
		close(done)
		sp.cancel()
		q.cond.Signal()
		return Drain{done}
	}
	giveUp := context.AfterFunc(ctx, sp.cancel)
	q.exempt++
	q.items = append(q.items, item{exempt: true, drained: func() {
		giveUp()
		sp.cancel()
		close(done)
	}})
	q.cond.Signal()
	return Drain{done}
}

func (q *Queue) run() {
	for {
		it, log, onPanic, ended, ok := q.next()
		if !ok {
			return
		}
		if ended.dropped > 0 {
			// What the episode cost, once it is over: the warning at its
			// start cannot say.
			log.Warn("matter.callbacks.overflow_ended",
				slog.Uint64("dropped", ended.dropped),
				slog.Uint64("total", ended.total))
		}
		if it.drained != nil {
			it.drained()
			continue
		}
		func() {
			defer func() {
				q.mu.Lock()
				q.busy = false
				q.mu.Unlock()
				it.g.Leave(inflight.DeviceCallbacks)
			}()
			// The host's code: the next callback runs whatever it does.
			if observe.Contain(log, "matter.callbacks.panic", "callback", func() { it.fn(it.ctx) }) && onPanic != nil {
				onPanic()
			}
		}()
	}
}

// episode is an overflow that ended: what it dropped, and all ever dropped.
type episode struct{ dropped, total uint64 }

// next waits for the next callback and takes it out; ok is false once the queue is
// stopped and ran empty, and its goroutine ends then. ended is the overflow this
// callback is the last of.
func (q *Queue) next() (it item, log *slog.Logger, onPanic func(), ended episode, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && q.running {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		q.alive = false
		return item{}, nil, nil, episode{}, false
	}
	if len(q.items) == 1 && q.overflowing {
		q.overflowing = false
		ended = episode{dropped: q.dropped - q.episodeBase, total: q.dropped}
	}
	it = q.items[0]
	q.items[0] = item{}
	q.items = q.items[1:]
	if it.exempt {
		q.exempt--
	}
	q.busy = it.drained == nil
	return it, q.logger(), q.onPanic, ended, true
}
