// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package clock_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// TestRetrySchedule_NeverShrinksBelowItsFirstInterval: a schedule built
// from out-of-range fields — a backoff below 1, NaN or negative, a negative
// initial or maximum interval, a negative jitter — never yields an
// interval below the first one nor one of 0 s or less, so work
// repeated without a timeout or count never repeats without a pause
// (review II, R3-api-3580; a hardening beyond matter.js).
func TestRetrySchedule_NeverShrinksBelowItsFirstInterval(t *testing.T) {
	t.Parallel()
	defaults := clock.RetrySchedule{InitialInterval: time.Second, BackoffFactor: 2, MaximumInterval: time.Hour, JitterFactor: 0.2}
	for name, o := range map[string]clock.RetrySchedule{
		"backoff 0.5":              {BackoffFactor: 0.5},
		"backoff -2":               {BackoffFactor: -2},
		"backoff NaN":              {BackoffFactor: math.NaN()},
		"initial -1s":              {InitialInterval: -time.Second},
		"maximum -1s":              {MaximumInterval: -time.Second},
		"jitter -3":                {JitterFactor: -3},
		"jitter NaN":               {JitterFactor: math.NaN()},
		"initial -1s, backoff 0.1": {InitialInterval: -time.Second, BackoffFactor: 0.1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := o.WithDefaults(defaults).Intervals(half)
			first, ok := s.Next()
			if !ok || first <= 0 {
				t.Fatalf("first interval %v, %v; want a positive one", first, ok)
			}
			for i := range 1000 {
				iv, ok := s.Next()
				if !ok {
					t.Fatalf("step %d: the schedule ended without a timeout or count", i)
				}
				if iv < min(first, defaults.InitialInterval) || iv <= 0 {
					t.Fatalf("step %d: interval %v, want at least %v", i, iv, min(first, defaults.InitialInterval))
				}
			}
		})
	}
}

func half() float64 { return 0.5 }

func draws(r *clock.RetryIntervals, n int) []time.Duration {
	var out []time.Duration
	for range n {
		d, ok := r.Next()
		if !ok {
			break
		}
		out = append(out, d)
	}
	return out
}

// TestRetryIntervals: what ends a run, what cuts an interval, and that a
// run starts over at Reset.
func TestRetryIntervals(t *testing.T) {
	t.Parallel()
	const s, ms = time.Second, time.Millisecond
	for _, tc := range []struct {
		name string
		in   clock.RetrySchedule
		n    int
		want []time.Duration
	}{
		{"unset", clock.RetrySchedule{}, 3, []time.Duration{s, 2 * s, 4 * s}},
		{"count", clock.RetrySchedule{MaximumCount: 2}, 3, []time.Duration{s, 2 * s}},
		{"timeout cuts the last", clock.RetrySchedule{Timeout: 4 * s}, 5, []time.Duration{s, 2 * s, s}},
		{"timeout reached exactly", clock.RetrySchedule{Timeout: 3 * s}, 5, []time.Duration{s, 2 * s}},
		{"timeout below the first", clock.RetrySchedule{Timeout: 100 * ms}, 5, []time.Duration{100 * ms}},
		{"maximum holds with the jitter", clock.RetrySchedule{JitterFactor: 0.5, MaximumInterval: 2100 * ms}, 3, []time.Duration{1250 * ms, 2100 * ms, 2100 * ms}},
		{"whole milliseconds of jitter", clock.RetrySchedule{InitialInterval: 5 * ms, JitterFactor: 0.5}, 2, []time.Duration{6 * ms, 12 * ms}},
		{"jitter past one", clock.RetrySchedule{JitterFactor: 7}, 1, []time.Duration{1500 * ms}},
		{"none in place of a default", clock.RetrySchedule{MaximumInterval: -1, JitterFactor: -1}.WithDefaults(clock.RetrySchedule{MaximumInterval: s, JitterFactor: 1}), 3, []time.Duration{s, 2 * s, 4 * s}},
	} {
		r := tc.in.Intervals(half)
		if got := draws(r, tc.n); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		r.Reset()
		if got := draws(r, tc.n); !slices.Equal(got, tc.want) {
			t.Errorf("%s, after Reset: %v, want %v", tc.name, got, tc.want)
		}
	}
	// A base that goes on growing never wraps.
	long := draws(clock.RetrySchedule{JitterFactor: 1}.Intervals(half), 100)
	if len(long) != 100 || long[99] != math.MaxInt64 {
		t.Errorf("the 100th interval is %v", long[len(long)-1])
	}
}

// TestRetryIntervals_Current: the interval that is due without its jitter,
// cut to the maximum.
func TestRetryIntervals_Current(t *testing.T) {
	t.Parallel()
	r := clock.RetrySchedule{InitialInterval: 2 * time.Second, MaximumInterval: 3 * time.Second, JitterFactor: 0.25}.Intervals(half)
	for i, want := range []time.Duration{2 * time.Second, 3 * time.Second, 3 * time.Second} {
		if got := r.Current(); got != want {
			t.Errorf("step %d: %v, want %v", i, got, want)
		}
		r.Next()
	}
}

// TestRetrySchedule_WithDefaults: only what is unset comes from the
// defaults.
func TestRetrySchedule_WithDefaults(t *testing.T) {
	t.Parallel()
	set := clock.RetrySchedule{Timeout: 1, MaximumCount: 2, InitialInterval: 3, BackoffFactor: 4, MaximumInterval: 5, JitterFactor: 6}
	other := clock.RetrySchedule{Timeout: 7, MaximumCount: 8, InitialInterval: 9, BackoffFactor: 10, MaximumInterval: 11, JitterFactor: 12}
	if got := set.WithDefaults(other); got != set {
		t.Errorf("a full schedule became %+v", got)
	}
	if got := (clock.RetrySchedule{}).WithDefaults(other); got != other {
		t.Errorf("an empty one became %+v", got)
	}
}
