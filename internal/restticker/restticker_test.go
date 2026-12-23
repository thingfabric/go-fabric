// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package restticker_test

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/restticker"
)

const interval = 50 * time.Millisecond

// next is how long until t ticks on clk; -1 for a stopped ticker.
func next(clk *clocktest.Fake) time.Duration {
	if armed := clk.Armed(); len(armed) > 0 {
		return armed[0]
	}
	return -1
}

func TestRestAndWake(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(0, 0))
	tk := restticker.New(clk, interval)
	want := func(step string, d time.Duration) {
		t.Helper()
		if got := next(clk); got != d {
			t.Errorf("%s: the next tick in %v, want %v", step, got, d)
		}
	}
	tick := func() { clk.Advance(next(clk)); <-tk.C() }
	want("new", interval)
	tick()
	tk.Rest(tk.Wakes(), 120*time.Millisecond, true)
	want("due in 120 ms", 150*time.Millisecond)
	clk.Advance(70 * time.Millisecond)
	tk.Wake()
	want("woken 70 ms into a rest", 30*time.Millisecond)
	tk.Wake()
	want("woken again", 30*time.Millisecond)
	tick()
	tk.Rest(tk.Wakes(), -time.Second, true)
	want("due already", interval)
	tick()
	tk.Rest(tk.Wakes(), time.Hour, true)
	want("due in an hour", restticker.MaxRest)
	clk.Advance(restticker.MaxRest - 10*time.Millisecond)
	tk.Wake()
	want("woken just before the tick", 10*time.Millisecond)
	tick()
	seen := tk.Wakes()
	tk.Wake()
	tk.Rest(seen, time.Second, true)
	want("woken while it looked", interval)
	tick()
	tk.Rest(tk.Wakes(), 0, false)
	want("nothing to do", -1)
	clk.Advance(7 * time.Millisecond)
	tk.Wake()
	want("woken from the stop", interval)
	tk.Stop()
	tk.Wake()
	tk.Rest(tk.Wakes(), time.Second, true)
	want("stopped for good", -1)
}

// TestRestMovesNoWork: work recorded at random instants and due at random
// times is handled at the instants a plain ticker handles it.
func TestRestMovesNoWork(t *testing.T) {
	t.Parallel()
	type item struct{ at, due time.Duration }
	var items []item
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: test input
	for at := time.Duration(0); at < 5*time.Minute; at += time.Duration(r.Int64N(int64(3 * time.Second))) {
		items = append(items, item{at, at + time.Duration(r.Int64N(int64(9*time.Second)))})
	}
	run := func(rest bool) (handled []time.Duration, ticks int) {
		clk := clocktest.New(time.Unix(0, 0))
		tk := restticker.New(clk, interval)
		var open []item
		todo := slices.Clone(items)
		handle := func() {
			ticks++
			seen, now := tk.Wakes(), clk.Monotonic()
			open = slices.DeleteFunc(open, func(i item) bool {
				if i.due <= now {
					handled = append(handled, now)
				}
				return i.due <= now
			})
			due := 24 * time.Hour // something far keeps it from stopping
			for _, i := range open {
				due = min(due, i.due-now)
			}
			if !rest {
				due = 0
			}
			tk.Rest(seen, due, true)
		}
		for clk.Monotonic() < 6*time.Minute {
			step := next(clk)
			if len(todo) > 0 {
				step = min(step, todo[0].at-clk.Monotonic())
			}
			clk.Advance(step)
			select {
			case <-tk.C():
				handle()
			default:
			}
			for len(todo) > 0 && todo[0].at <= clk.Monotonic() {
				open, todo = append(open, todo[0]), todo[1:]
				tk.Wake()
			}
		}
		return handled, ticks
	}
	plain, every := run(false)
	rested, few := run(true)
	if !slices.Equal(plain, rested) || len(plain) != len(items) {
		t.Errorf("%d of %d items handled at other instants than a plain ticker's %d", len(rested), len(items), len(plain))
	}
	if few*3 > every {
		t.Errorf("%d ticks with rests, %d without", few, every)
	}
}
