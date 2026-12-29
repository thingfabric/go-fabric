// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/util/hostTimeZone.ts (matterjs-server) — pin lifts are followed function by function.

package timesync

import (
	"cmp"
	"slices"
	"time"
)

// The range a plan looks at around its instant, matterjs-server's at 9df552b
// (packages/ws-controller/src/util/hostTimeZone.ts:19-25, SCAN_BACK_DAYS to
// PROBE_DAYS): back far enough to find the start of a DST period that is
// running, ahead past the next one, and a probe behind the last change that
// outlasts any yearly cycle, so that an offset without a change within it is
// a permanent one.
const (
	scanBack    = 400 * 24 * time.Hour
	scanForward = 550 * 24 * time.Hour
	probe       = 400 * 24 * time.Hour
)

// defaultListSize is the length of a node's TimeZone and DSTOffset lists when
// it reports none (matterjs-server
// packages/ws-controller/src/controller/timeSyncCommands.ts:21-26 at 9df552b).
const defaultListSize = 2

// Limits are the lengths of a node's lists: its TimeZoneListMaxSize and
// DSTOffsetListMaxSize. A 0 is the length a node that reports none is taken
// to have, 2.
type Limits struct{ TimeZones, DSTOffsets int }

// Regime is a standard offset from UTC, without any DST.
type Regime struct {
	Offset time.Duration
	// From is when it takes over; zero for the one in effect at the plan's
	// instant.
	From time.Time
}

// Window is a time during which a DST offset is added to that of the
// regime in effect.
type Window struct {
	Offset time.Duration
	// From is when it begins; zero when it began before the range the plan
	// looks at.
	From time.Time
	// Until is when it ends; zero when it does not.
	Until time.Time
}

// Plan is a zone's offsets from one instant on, split as the
// TimeSynchronization cluster takes them. For every instant it covers, the
// regime in effect and the window in effect add up to the zone's offset.
type Plan struct {
	// Regimes are the entries of the TimeZone list, one or two in
	// chronological order.
	Regimes []Regime
	// Windows are the entries of the DSTOffset list, chronological and
	// without overlap; only the last may have no end. Empty for a zone that
	// has one offset throughout.
	Windows []Window
}

// segment is a time with one offset; a zero start began before the range,
// a zero end is not in view.
type segment struct {
	offset     time.Duration
	start, end time.Time
}

// PlanOf is loc's offsets from the instant from on, within a node's list
// limits: at most two regimes (Limits above 2 or below 1 are brought into
// that range) and at least one window for a zone that needs one. It is a
// pure function; loc must not be nil.
//
// Mirrors matterjs-server packages/ws-controller/src/util/hostTimeZone.ts:216-272
// at 9df552b (timeZonePlan). The transitions come from
// [time.Time.ZoneBounds] where the source samples the zone once a day, so
// two changes within one day are both seen.
func PlanOf(loc *time.Location, from time.Time, l Limits) Plan {
	from = from.In(loc)
	all := segments(from)
	// A change that is over must not decide what the offset is now.
	covered := all[slices.IndexFunc(all, func(s segment) bool { return s.end.IsZero() || s.end.After(from) }):]
	windows := limit(l.DSTOffsets)
	runs := [][]segment{covered}
	if min(limit(l.TimeZones), 2) == 2 {
		if i := permanentChange(covered); i > 0 {
			// Each part has a base of its own, and so may need more windows
			// than the node holds. One left out would put the node on a
			// base that is not in effect yet: then the change stays a window.
			if split := [][]segment{covered[:i], covered[i:]}; windowsOf(split) <= windows {
				runs = split
			}
		}
	}
	var p Plan
	for i, run := range runs {
		r := Regime{Offset: base(run)}
		if i > 0 {
			r.From = run[0].start
		}
		p.Regimes = append(p.Regimes, r)
		for _, s := range run {
			if s.offset != r.Offset && len(p.Windows) < windows {
				p.Windows = append(p.Windows, Window{Offset: s.offset - r.Offset, From: s.start, Until: s.end})
			}
		}
	}
	// A node whose last window ended cannot tell its local time before the
	// next push: a free slot says that the regime's offset holds alone from there.
	if n := len(p.Windows); n > 0 && n < windows && !p.Windows[n-1].Until.IsZero() {
		p.Windows = append(p.Windows, Window{From: p.Windows[n-1].Until})
	}
	return p
}

// NextChange is the first instant after after at which the plan's offset
// changes; false when it does not. Mirrors matterjs-server
// packages/ws-controller/src/util/hostTimeZone.ts:279-291 at 9df552b
// (nextOffsetChangeMs).
func (p Plan) NextChange(after time.Time) (next time.Time, ok bool) {
	at := func(t time.Time) {
		if t.After(after) && (!ok || t.Before(next)) {
			next, ok = t, true
		}
	}
	for _, r := range p.Regimes {
		at(r.From)
	}
	for _, w := range p.Windows {
		at(w.From)
		at(w.Until)
	}
	return next, ok
}

// limit is a list length as a plan uses it.
func limit(n int) int {
	if n == 0 {
		return defaultListSize
	}
	return max(n, 1)
}

// segments are the times of one offset around from, chronological and without a
// gap (offsetSegments, matterjs-server
// packages/ws-controller/src/util/hostTimeZone.ts:106-138 at 9df552b). from is
// in the zone.
func segments(from time.Time) []segment {
	at, last := from.Add(-scanBack), from.Add(scanForward)
	out := []segment{{offset: offsetAt(at)}}
	for {
		change, ok := changeAfter(at, last)
		if !ok {
			break
		}
		out[len(out)-1].end = change
		out = append(out, segment{offset: offsetAt(change), start: change})
		at = change
	}
	if s := &out[len(out)-1]; !s.start.IsZero() {
		s.end, _ = changeAfter(s.start, s.start.Add(probe))
	}
	return out
}

// changeAfter is the first instant after t, last included, at which the
// offset of t's zone changes. A bound of ZoneBounds is not yet a change: past
// the listed transitions the zone's rule is evaluated year by year, which puts
// one at New Year, and two neighbouring zones may differ in their name only.
func changeAfter(t, last time.Time) (time.Time, bool) {
	was := offsetAt(t)
	for {
		_, end := t.ZoneBounds()
		if end.IsZero() || end.After(last) {
			return time.Time{}, false
		}
		if offsetAt(end) != was {
			return end, true
		}
		t = end
	}
}

func offsetAt(t time.Time) time.Duration {
	_, s := t.Zone()
	return time.Duration(s) * time.Second
}

// base is the standard offset of a run: its lowest.
func base(run []segment) time.Duration {
	return slices.MinFunc(run, func(a, b segment) int { return cmp.Compare(a.offset, b.offset) }).offset
}

// permanentChange is the index of the segment from which a new base holds for
// good, 0 when there is none. Three conditions tell such a change from a season
// (permanentChangeIndex, matterjs-server
// packages/ws-controller/src/util/hostTimeZone.ts:192-205 at 9df552b): the last
// segment has no end in view; the base before differs from the base after; and
// the base before does not come back.
func permanentChange(covered []segment) int {
	if !covered[len(covered)-1].end.IsZero() {
		return 0
	}
	for i := 1; i < len(covered); i++ {
		before, after := base(covered[:i]), covered[i:]
		if before != base(after) && !slices.ContainsFunc(after, func(s segment) bool { return s.offset == before }) {
			return i
		}
	}
	return 0
}

// windowsOf is how many windows the runs need: one for each segment above its
// run's base (windowsNeeded, matterjs-server
// packages/ws-controller/src/util/hostTimeZone.ts:208-213 at 9df552b).
func windowsOf(runs [][]segment) (n int) {
	for _, run := range runs {
		b := base(run)
		for _, s := range run {
			if s.offset != b {
				n++
			}
		}
	}
	return n
}
