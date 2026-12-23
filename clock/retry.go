// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package clock

import (
	"math"
	"time"
)

// RetrySchedule says how long to wait between repetitions: the interval
// begins at InitialInterval, grows by BackoffFactor each time, gets a
// random part added and is then cut to MaximumInterval. It is the one
// schedule of the module's repeated work — DNS-SD queries and broadcasts,
// sustained subscriptions — and matter.js's RetrySchedule.Configuration
// (packages/general/src/net/RetrySchedule.ts:67-109 at effbe2151).
//
// A zero field is unset: the owner of a schedule fills it from its own
// default ([RetrySchedule.WithDefaults]); in the schedule that runs it
// means an initial interval of 1 s, a backoff of 2, and no timeout, no
// count limit, no maximum and no jitter. In matter.js only an absent field
// is unset: a timeout or a maximum count of 0 yields no interval there
// (RetrySchedule.ts:42).
//
// A field out of range is taken as the nearest value that keeps every
// interval at least the first one: an initial interval below 0 as unset, a
// backoff below 1 (or NaN) as 1, a maximum interval below 0 as none and a
// jitter factor outside [0, 1] (or NaN) as the bound it passed (0 for NaN).
// A negative maximum or jitter therefore says "none" where a default would
// fill a zero. matter.js takes the fields as given; this module's hardening
// (review II, R3-api-3580): a schedule that shrinks without an end would
// repeat without a pause.
type RetrySchedule struct {
	// Timeout bounds the schedule's total time.
	Timeout time.Duration
	// MaximumCount bounds the number of intervals.
	MaximumCount int
	// InitialInterval is the first interval.
	InitialInterval time.Duration
	// BackoffFactor multiplies the interval after each step.
	BackoffFactor float64
	// MaximumInterval caps an interval, jitter included.
	MaximumInterval time.Duration
	// JitterFactor adds up to this fraction of the interval, at random.
	JitterFactor float64
}

// WithDefaults is the schedule with its unset fields taken from defaults.
// Mirrors matter.js packages/general/src/net/RetrySchedule.ts:114-119 at
// effbe2151.
func (s RetrySchedule) WithDefaults(defaults RetrySchedule) RetrySchedule {
	if s.Timeout == 0 {
		s.Timeout = defaults.Timeout
	}
	if s.MaximumCount == 0 {
		s.MaximumCount = defaults.MaximumCount
	}
	if s.InitialInterval == 0 {
		s.InitialInterval = defaults.InitialInterval
	}
	if s.BackoffFactor == 0 {
		s.BackoffFactor = defaults.BackoffFactor
	}
	if s.MaximumInterval == 0 {
		s.MaximumInterval = defaults.MaximumInterval
	}
	if s.JitterFactor == 0 {
		s.JitterFactor = defaults.JitterFactor
	}
	return s
}

// inRange is the schedule that runs, by the rules at [RetrySchedule].
func (s RetrySchedule) inRange() RetrySchedule {
	if s.InitialInterval <= 0 {
		s.InitialInterval = time.Second
	}
	if s.BackoffFactor == 0 {
		s.BackoffFactor = 2
	}
	s.BackoffFactor = atLeast(1, s.BackoffFactor)
	s.MaximumInterval = max(s.MaximumInterval, 0)
	s.JitterFactor = min(atLeast(0, s.JitterFactor), 1)
	return s
}

// atLeast is v, or low where v is below it or NaN.
func atLeast(low, v float64) float64 {
	if v >= low {
		return v
	}
	return low
}

// Intervals starts the schedule. random draws the jitter, a number in
// [0, 1).
func (s RetrySchedule) Intervals(random func() float64) *RetryIntervals {
	r := &RetryIntervals{schedule: s.inRange(), random: random}
	r.Reset()
	return r
}

// RetryIntervals is one run of a [RetrySchedule]. It is not safe for
// concurrent use.
type RetryIntervals struct {
	schedule RetrySchedule
	random   func() float64
	// base is the next interval without jitter and maximum.
	base    time.Duration
	count   int
	elapsed time.Duration
}

// Reset starts the run over.
func (r *RetryIntervals) Reset() {
	r.base, r.count, r.elapsed = r.schedule.InitialInterval, 0, 0
}

// Current is the interval the next step waits, its jitter not counted.
func (r *RetryIntervals) Current() time.Duration { return r.capped(r.base) }

// Next is the next interval to wait, false once the schedule's timeout or
// count is used up. Mirrors matter.js
// packages/general/src/net/RetrySchedule.ts:28-60 at effbe2151: the jitter
// is whole milliseconds, the last interval is cut to what the timeout
// leaves, and the maximum counts with the jitter.
func (r *RetryIntervals) Next() (time.Duration, bool) {
	s := &r.schedule
	if (s.Timeout != 0 && r.elapsed >= s.Timeout) || (s.MaximumCount != 0 && r.count >= s.MaximumCount) {
		return 0, false
	}
	jitterMs := math.Floor(s.JitterFactor * float64(r.base) / float64(time.Millisecond) * r.random())
	interval := saturated(float64(r.base) + jitterMs*float64(time.Millisecond))
	if s.Timeout != 0 {
		interval = min(interval, s.Timeout-r.elapsed)
	}
	interval = r.capped(interval)
	r.count++
	r.elapsed += interval
	r.base = saturated(float64(r.base) * s.BackoffFactor)
	return interval, true
}

func (r *RetryIntervals) capped(d time.Duration) time.Duration {
	if m := r.schedule.MaximumInterval; m != 0 {
		return min(d, m)
	}
	return d
}

// saturated converts to a Duration, holding at the largest one: a base that
// goes on growing never wraps.
func saturated(ns float64) time.Duration {
	if ns >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(ns)
}
