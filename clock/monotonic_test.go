// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package clock_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// wrapped is a clock wrapper of the shape every owner's own clock takes:
// it embeds the Clock it decorates and overrides one method.
type wrapped struct {
	clock.Clock
	afters int
}

func (w *wrapped) AfterFunc(d time.Duration, f func()) clock.Timer {
	w.afters++
	return w.Clock.AfterFunc(d, f)
}

func TestSystemMonotonicAdvancesAndIsTheNilClocks(t *testing.T) {
	t.Parallel()
	first := clock.System{}.Monotonic()
	if first < 0 {
		t.Fatalf("System.Monotonic() = %v, want a non-negative reading", first)
	}
	if viaNil := clock.MonotonicOf(nil); viaNil < first {
		t.Fatalf("MonotonicOf(nil) = %v, before the earlier System reading %v", viaNil, first)
	}
	time.Sleep(time.Millisecond)
	if later := (clock.System{}).Monotonic(); later <= first {
		t.Fatalf("System.Monotonic() = %v after a sleep, not after %v", later, first)
	}
	wall := clock.WallOf(nil, clock.System{}.Monotonic())
	if d := time.Since(wall); d < 0 || d > time.Minute {
		t.Fatalf("WallOf(nil, now) = %v, %v from the system clock", wall, d)
	}
}

// TestWrapperKeepsTheMonotonicReading: a wrapper that embeds a Clock
// tells the monotonic reading of the clock it wraps — a wall step moves
// its Now and not its Monotonic, and WallOf converts on the wrapped clock.
func TestWrapperKeepsTheMonotonicReading(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	f := clocktest.New(start)
	w := &wrapped{Clock: f}
	f.Advance(time.Second)
	f.StepWall(time.Hour)
	if got := clock.MonotonicOf(w); got != time.Second {
		t.Fatalf("MonotonicOf(wrapper) = %v after a 1s advance and a 1h wall step, want 1s", got)
	}
	if got, want := clock.WallOf(w, w.Monotonic()-time.Second), start.Add(time.Hour); !got.Equal(want) {
		t.Fatalf("WallOf(wrapper, now-1s) = %v, want %v", got, want)
	}
}
