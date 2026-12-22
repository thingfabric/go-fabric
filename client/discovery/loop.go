// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"errors"
	"sync"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
)

// ErrClosed is returned by an operation on a [Names] that has been closed.
var ErrClosed = errors.New("discovery: closed")

// clock is the time source of a [Names], the module's port
// ([fabricclock.Clock]). Production uses the wall clock; tests substitute
// a [thingfabric.dev/go-fabric/clock/clocktest.Fake] that fires timers
// on demand.
type clock = fabricclock.Clock

// loop is the lock over a [Names]'s state and the work a turn defers. A
// turn is one exported call, one received packet or one timer; it holds
// the lock, runs, and then drains the microtask queue and the macrotask
// queue (each macrotask followed by its own microtasks) — the ordering
// matter.js gets from its event loop, and the one its coalescing (one
// query packet per tick, one service notification per batch of record
// changes) relies on. What it decided to hand to the outside goes out
// after it released the lock.
type loop struct {
	// done is closed when no turn runs any more.
	done chan struct{}

	// mu guards the cache's state and the fields below.
	mu     sync.Mutex
	closed bool
	micro  []func()
	macro  []func()
	timers map[*timer]struct{}
	// outbox is what the turns have to hand to the outside — query packets
	// and watch callbacks — in the order they decided it; delivering is
	// open while a goroutine hands it out.
	outbox     []func()
	delivering chan struct{}
}

func newLoop() *loop {
	return &loop{done: make(chan struct{}), timers: make(map[*timer]struct{})}
}

// post is call for a caller that has nothing to do with the error. It
// reports false on a closed cache. Never call it from a turn.
func (l *loop) post(fn func()) bool { return l.call(fn) == nil }

// call runs fn as one turn: when it returns, fn and the micro- and
// macrotasks it deferred have run, and what the turn put in the outbox has
// been handed out, or is about to be by the goroutine that hands out what
// was before it. Never call it from a turn.
func (l *loop) call(fn func()) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrClosed
	}
	l.exec(fn)
	l.deliver()
	return nil
}

// send puts out in the outbox. Called from a turn; out runs without the
// lock.
func (l *loop) send(out func()) { l.outbox = append(l.outbox, out) }

// deliver empties the outbox in order, releasing the lock for each output,
// unless another goroutine does so already or a caller up this goroutine's
// stack: an output that begins a turn leaves what that turn adds to the
// delivery it is part of. The caller holds the lock.
func (l *loop) deliver() {
	if l.delivering != nil {
		return
	}
	done := make(chan struct{})
	l.delivering = done
	defer func() {
		l.delivering = nil
		close(done)
	}()
	for len(l.outbox) > 0 {
		out := l.outbox[0]
		l.outbox[0] = nil
		l.outbox = l.outbox[1:]
		func() {
			l.mu.Unlock()
			defer l.mu.Lock()
			out()
		}()
	}
}

// close runs fn as the last turn, stops every timer, drops what has not
// been handed out and waits for the output being handed out.
func (l *loop) close(fn func()) {
	l.mu.Lock()
	fn()
	for t := range l.timers {
		t.stop()
	}
	l.outbox = nil
	l.closed = true
	delivering := l.delivering
	close(l.done)
	l.mu.Unlock()
	if delivering != nil {
		<-delivering
	}
}

// exec runs one turn's fn and everything it deferred.
func (l *loop) exec(fn func()) {
	fn()
	l.drainMicro()
	for len(l.macro) > 0 {
		m := l.macro[0]
		l.macro = l.macro[1:]
		m()
		l.drainMicro()
	}
}

func (l *loop) drainMicro() {
	for len(l.micro) > 0 {
		m := l.micro[0]
		l.micro = l.micro[1:]
		m()
	}
}

// microtask defers fn to run after the current turn's own work (matter.js:
// an awaited promise continuation).
func (l *loop) microtask(fn func()) { l.micro = append(l.micro, fn) }

// macrotask defers fn to run after the current turn's own work and its
// microtasks (matter.js: Time.sleep(…, 0)).
func (l *loop) macrotask(fn func()) { l.macro = append(l.macro, fn) }

// timer is one armed timer of the cache. It belongs to the turn that armed
// it: firing is a turn of its own, which runs nothing once the timer was
// stopped, also when it had fired by then and waited for the lock.
type timer struct {
	loop  *loop
	clock fabricclock.Timer
}

// after arms a timer that runs fn as a turn once d has passed. Called from
// a turn, or before the cache is shared.
func (l *loop) after(c clock, d time.Duration, fn func()) *timer {
	t := &timer{loop: l}
	l.timers[t] = struct{}{}
	t.clock = c.AfterFunc(d, func() {
		l.post(func() {
			if _, armed := l.timers[t]; !armed {
				return
			}
			delete(l.timers, t)
			fn()
		})
	})
	return t
}

// stop disarms the timer. Called from a turn; stopping one that has fired
// or was stopped does nothing.
func (t *timer) stop() {
	delete(t.loop.timers, t)
	t.clock.Stop()
}
