// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package restticker is the ticker of a loop that polls while it has work and
// rests while it knows when the next work is due: the subscription engine's and
// the bridge's acknowledgement pump's. A tick comes at what is due or less than
// an interval after it, never before, as a plain ticker's does; resting saves
// the wake-ups in between, and a fake clock goes to the next real deadline
// instead of tick by tick. The ticks are whole intervals apart as long as a
// tick is handled at the instant it came, as on a fake clock; on a real one
// each rest is measured from the end of the handling, so the grid moves on by
// the time that took.
package restticker

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// MaxRest bounds one rest. What is due is often a wall-clock instant, and the
// wall clock can be set while the loop rests.
const MaxRest = 5 * time.Second

// Ticker is the loop's ticker. The loop receives from [Ticker.C], works, and
// calls [Ticker.Rest] with what it then knows; whoever gives it work it may not
// know of calls [Ticker.Wake] after the work is recorded.
type Ticker struct {
	clk      clock.Clock
	interval time.Duration
	ticker   clock.Ticker

	mu sync.Mutex
	// wakes counts the calls of Wake ([Ticker.Wakes]).
	wakes uint64
	// period is what ticker runs at, 0 while it is stopped.
	period time.Duration
	// base is where the interval's grid starts and next the tick to come, both
	// on the clock's monotonic reading.
	base, next time.Duration
	stopped    bool
}

// New starts a ticker of interval on clk.
func New(clk clock.Clock, interval time.Duration) *Ticker {
	now := clock.MonotonicOf(clk)
	return &Ticker{clk: clk, interval: interval, ticker: clk.NewTicker(interval), period: interval, base: now, next: now + interval}
}

// C is the channel the ticks arrive on.
func (t *Ticker) C() <-chan time.Time { return t.ticker.C() }

// Wakes is the number of wakes so far: the loop reads it before it looks for
// its next work, and hands it to [Ticker.Rest].
func (t *Ticker) Wakes() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.wakes
}

// Rest sets the next tick after one was handled: the first of the grid at or
// after due from now, at most [MaxRest] away. Without work (ok false) the ticker
// stops until it is woken. A wake since seen keeps the next tick at the
// interval.
func (t *Ticker) Rest(seen uint64, due time.Duration, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.stopped:
		return
	case t.wakes != seen:
		due = 0
	case !ok:
		t.period = 0
		t.ticker.Stop()
		return
	}
	n := max((min(due, MaxRest)+t.interval-1)/t.interval, 1)
	t.base = clock.MonotonicOf(t.clk)
	t.setLocked(n * t.interval)
}

// Wake brings the next tick within the interval: from a rest to the grid's next
// tick, from a stop to an interval from now.
func (t *Ticker) Wake() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.wakes++
	now := clock.MonotonicOf(t.clk)
	switch {
	case t.stopped:
	case t.period == 0:
		t.base = now
		t.setLocked(t.interval)
	case t.next-now > t.interval:
		t.setLocked(t.interval - (now-t.base)%t.interval)
	}
}

// setLocked makes the next tick d from now.
func (t *Ticker) setLocked(d time.Duration) {
	t.next = clock.MonotonicOf(t.clk) + d
	if d != t.period {
		t.period = d
		t.ticker.Reset(d)
	}
}

// Stop ends the ticker for good.
func (t *Ticker) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	t.ticker.Stop()
}
