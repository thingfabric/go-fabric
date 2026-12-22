// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package clock

import "time"

// MonotonicOf is the [Clock.Monotonic] reading of c, of [System] when c is
// nil: elapsed time that only advances, unaffected by a wall-clock step
// (an NTP correction, a manual clock set). Code that measures an interval
// — a session's activity threshold, a peer-loss cutoff, the age of a
// cache entry — reads it here and converts to the wall clock only for
// exposure, the way matter.js keeps its timestamps on Time.nowUs (the
// monotonic reading, packages/general/src/time/Time.ts:53-64 at effbe2151)
// and reports them through the current wall-clock offset
// (packages/protocol/src/session/Session.ts:158-165).
func MonotonicOf(c Clock) time.Duration { return Or(c).Monotonic() }

// WallOf converts a [Clock.Monotonic] reading taken from c into the wall-clock
// time c reads now for it — matter.js Session.ts:158-165 at
// effbe2151 (wallClockActivity: `timestamp + (Time.nowMs - Time.nowUs)`).
// Whether a reading was taken at all is the caller's to know.
func WallOf(c Clock, mono time.Duration) time.Time {
	c = Or(c)
	return c.Now().Add(mono - MonotonicOf(c))
}

// systemStart anchors [System.Monotonic]: a reading with time.Now's
// monotonic component, so the difference ignores wall-clock steps.
var systemStart = time.Now()

// Monotonic implements [Clock] on the monotonic reading time.Now
// carries (time.Time.Sub uses it when both operands have one).
func (System) Monotonic() time.Duration { return time.Since(systemStart) }
