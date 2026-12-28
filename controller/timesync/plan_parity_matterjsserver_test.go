// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package timesync

import (
	"testing"
	"time"
	_ "time/tzdata" // the zones as this toolchain has them, whatever the machine holds
)

// The cases of matterjs-server's packages/ws-controller/test/HostTimeZoneTest.ts
// at 9df552b, by name.

var (
	jan2026 = utc(2026, 1, 15, 0)
	jul2026 = utc(2026, 7, 1, 0)

	bothMax     = Limits{TimeZones: 2, DSTOffsets: 2}
	oneTimeZone = Limits{TimeZones: 1, DSTOffsets: 2}
)

const day = 24 * time.Hour

func utc(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// regimeAt and nodeOffset are what a node makes of a plan: the last entry
// whose start has passed counts, and a window past its end adds nothing.
func regimeAt(p Plan, at time.Time) time.Duration {
	active := p.Regimes[0]
	for _, r := range p.Regimes[1:] {
		if !r.From.After(at) {
			active = r
		}
	}
	return active.Offset
}

func nodeOffset(p Plan, at time.Time) time.Duration {
	var active *Window
	for i := range p.Windows {
		if !p.Windows[i].From.After(at) {
			active = &p.Windows[i]
		}
	}
	if active == nil || (!active.Until.IsZero() && !active.Until.After(at)) {
		return regimeAt(p, at)
	}
	return regimeAt(p, at) + active.Offset
}

func wantMatches(t *testing.T, name string, at time.Time, l Limits) {
	t.Helper()
	loc := zone(t, name)
	if got, want := nodeOffset(PlanOf(loc, at, l), at), offsetAt(at.In(loc)); got != want {
		t.Errorf("%s at %s with %+v: a node computes %v, the zone has %v", name, at, l, got, want)
	}
}

// wantHolds checks one plan hour by hour: a node lives on it until the next.
func wantHolds(t *testing.T, name string, at time.Time, span time.Duration, l Limits) {
	t.Helper()
	loc := zone(t, name)
	p := PlanOf(loc, at, l)
	for x := at; !x.After(at.Add(span)); x = x.Add(time.Hour) {
		if got, want := nodeOffset(p, x), offsetAt(x.In(loc)); got != want {
			t.Fatalf("%s, plan of %s at %s: a node computes %v, the zone has %v", name, at, x, got, want)
		}
	}
}

func wantWindow(t *testing.T, w Window, offset time.Duration, from, until time.Time) {
	t.Helper()
	if w.Offset != offset || !w.From.Equal(from) || !w.Until.Equal(until) {
		t.Errorf("window %+v, want %v from %s until %s", w, offset, from, until)
	}
}

func TestSegmentsParityMatterjsServer(t *testing.T) {
	t.Parallel()
	t.Run("returns gap-free chronological segments that agree with the zone's offsets", func(t *testing.T) {
		t.Parallel()
		loc := zone(t, "Europe/Berlin")
		s := segments(jan2026.In(loc))
		if len(s) < 2 || !s[0].start.IsZero() || s[len(s)-1].end.IsZero() {
			t.Fatalf("segments %+v", s)
		}
		for i := range s {
			at := jan2026.Add(-398 * day)
			if i > 0 {
				if !s[i].start.Equal(s[i-1].end) {
					t.Errorf("a gap before segment %d: %+v", i, s)
				}
				at = s[i].start.Add(day)
			}
			if got := offsetAt(at.In(loc)); got != s[i].offset {
				t.Errorf("segment %d has %v, the zone %v", i, s[i].offset, got)
			}
		}
	})
	t.Run("reports a single open-ended segment for a zone without transitions", func(t *testing.T) {
		t.Parallel()
		s := segments(jan2026.In(zone(t, "America/Phoenix")))
		if len(s) != 1 || s[0] != (segment{offset: -7 * time.Hour}) {
			t.Errorf("segments %+v", s)
		}
	})
	t.Run("leaves a permanently adopted offset open-ended rather than closing it at the scan edge", func(t *testing.T) {
		t.Parallel()
		s := segments(utc(2016, 1, 15, 0).In(zone(t, "Europe/Istanbul")))
		last := s[len(s)-1]
		if last.offset != 3*time.Hour || !last.start.Equal(utc(2016, 3, 27, 1)) || !last.end.IsZero() {
			t.Errorf("last segment %+v", last)
		}
	})
}

func TestPlanOfParityMatterjsServer(t *testing.T) {
	t.Parallel()
	springs := []time.Time{utc(2026, 3, 29, 1), utc(2027, 3, 28, 1)}
	autumns := []time.Time{utc(2026, 10, 25, 1), utc(2027, 10, 31, 1)}

	t.Run("emits the upcoming DST window for a northern-hemisphere zone", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Europe/Berlin"), jan2026, bothMax)
		if p.Regimes[0].Offset != time.Hour || len(p.Windows) != 2 {
			t.Fatalf("plan %+v", p)
		}
		wantWindow(t, p.Windows[0], time.Hour, springs[0], autumns[0])
		wantWindow(t, p.Windows[1], time.Hour, springs[1], autumns[1])
	})
	t.Run("stays correct across a transition for the whole span a node holds it", func(t *testing.T) {
		t.Parallel()
		wantHolds(t, "Europe/Berlin", jan2026, 300*day, bothMax)
		wantHolds(t, "Australia/Sydney", jan2026, 300*day, bothMax)
		wantHolds(t, "America/Asuncion", utc(2024, 1, 1, 12), 300*day, bothMax)
	})
	t.Run("emits the currently-active window when already in DST", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Europe/Berlin"), jul2026, bothMax)
		if p.Regimes[0].Offset != time.Hour {
			t.Fatalf("plan %+v", p)
		}
		wantWindow(t, p.Windows[0], time.Hour, springs[0], autumns[0])
	})
	t.Run("emits no windows for a zone without DST", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "America/Phoenix"), jan2026, bothMax)
		if p.Regimes[0].Offset != -7*time.Hour || len(p.Windows) != 0 {
			t.Errorf("plan %+v", p)
		}
	})
	t.Run("terminates a truncated list so the node does not drop it when the last window expires", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Europe/Berlin"), jan2026, Limits{TimeZones: 2, DSTOffsets: 3})
		if len(p.Windows) != 3 {
			t.Fatalf("plan %+v", p)
		}
		wantWindow(t, p.Windows[2], 0, p.Windows[1].Until, time.Time{})
	})
	t.Run("respects maxWindows and raises values below the spec minimum of 1", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{1, -1} {
			p := PlanOf(zone(t, "Europe/Berlin"), jul2026, Limits{TimeZones: 2, DSTOffsets: n})
			if len(p.Windows) != 1 || nodeOffset(p, jul2026) != 2*time.Hour {
				t.Errorf("limit %d: plan %+v", n, p)
			}
		}
	})
	t.Run("emits the currently-active window for a southern-hemisphere zone spanning New Year", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Australia/Sydney"), jan2026, bothMax)
		w := p.Windows[0]
		if p.Regimes[0].Offset != 10*time.Hour || w.Offset != time.Hour || w.From.IsZero() || !w.From.Before(jan2026) || !w.Until.After(jan2026) {
			t.Errorf("plan %+v", p)
		}
	})

	// Standard-offset regimes.
	almaty := utc(2024, 1, 15, 0)
	t.Run("states a pending permanent reduction as a second regime rather than a DST delta", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Asia/Almaty"), almaty, bothMax)
		if len(p.Regimes) != 2 || p.Regimes[0] != (Regime{Offset: 6 * time.Hour}) || p.Regimes[1].Offset != 5*time.Hour ||
			!p.Regimes[1].From.Equal(utc(2024, 2, 29, 18)) || len(p.Windows) != 0 {
			t.Errorf("plan %+v", p)
		}
	})
	t.Run("states a pending permanent adoption of a higher offset as a second regime", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Europe/Istanbul"), utc(2016, 1, 15, 0), bothMax)
		if len(p.Regimes) != 2 || p.Regimes[0].Offset != 2*time.Hour || p.Regimes[1].Offset != 3*time.Hour ||
			!p.Regimes[1].From.Equal(utc(2016, 3, 27, 1)) || len(p.Windows) != 0 {
			t.Errorf("plan %+v", p)
		}
	})
	t.Run("falls back to a DST delta when the node holds only one TimeZone entry", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Asia/Almaty"), almaty, oneTimeZone)
		if len(p.Regimes) != 1 || p.Regimes[0].Offset != 5*time.Hour || len(p.Windows) == 0 || p.Windows[0].Offset != time.Hour {
			t.Errorf("plan %+v", p)
		}
		wantMatches(t, "Asia/Almaty", almaty, oneTimeZone)
	})
	t.Run("keeps the regime count inside the cluster's range whatever the node reports", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{-1, 0, 1, 2, 5} {
			p := PlanOf(zone(t, "Asia/Almaty"), almaty, Limits{TimeZones: n, DSTOffsets: 2})
			if len(p.Regimes) < 1 || len(p.Regimes) > 2 || nodeOffset(p, almaty) != 6*time.Hour {
				t.Errorf("limit %d: plan %+v", n, p)
			}
		}
	})
	t.Run("does not split a zone that is merely mid-DST at the sync instant", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Australia/Sydney"), jan2026, bothMax)
		if len(p.Regimes) != 1 || p.Regimes[0].Offset != 10*time.Hour || p.Windows[0].Offset != time.Hour {
			t.Errorf("plan %+v", p)
		}
	})
	t.Run("does not split an ordinary DST zone or a recurring seasonal dip", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			zone string
			year int
		}{{"Europe/Berlin", 2026}, {"America/New_York", 2026}, {"Africa/Casablanca", 2022}} {
			for _, m := range []time.Month{1, 4, 7, 10} {
				if p := PlanOf(zone(t, c.zone), utc(c.year, m, 10, 0), bothMax); len(p.Regimes) != 1 {
					t.Errorf("%s in month %d: %+v", c.zone, m, p)
				}
			}
		}
	})
	t.Run("keeps real DST windows alongside a pending permanent change", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "America/Asuncion"), utc(2024, 1, 1, 12), bothMax)
		if len(p.Regimes) != 2 || p.Regimes[0].Offset != -4*time.Hour || p.Regimes[1].Offset != -3*time.Hour ||
			!p.Regimes[1].From.Equal(utc(2024, 10, 6, 4)) || p.Windows[0].Offset != time.Hour || !p.Windows[0].Until.Equal(utc(2024, 3, 24, 3)) {
			t.Errorf("plan %+v", p)
		}
		for _, at := range []time.Time{utc(2024, 1, 1, 12), utc(2024, 6, 1, 0), utc(2024, 11, 1, 0)} {
			wantMatches(t, "America/Asuncion", at, bothMax)
		}
	})
	t.Run("declines to split when the node cannot hold the deltas the split would need", func(t *testing.T) {
		t.Parallel()
		at := utc(2018, 9, 10, 12)
		roomy := PlanOf(zone(t, "America/Dawson"), at, Limits{TimeZones: 2, DSTOffsets: 4})
		deltas := 0
		for _, w := range roomy.Windows {
			if w.Offset != 0 {
				deltas++
			}
		}
		if len(roomy.Regimes) != 2 || deltas != 2 {
			t.Errorf("with room: %+v", roomy)
		}
		tight := Limits{TimeZones: 2, DSTOffsets: 1}
		p := PlanOf(zone(t, "America/Dawson"), at, tight)
		if len(p.Regimes) != 1 || p.Regimes[0].Offset != -8*time.Hour {
			t.Errorf("without: %+v", p)
		}
		wantHolds(t, "America/Dawson", at, 54*day, tight)
		if next, ok := p.NextChange(at); !ok || !next.Equal(utc(2018, 11, 4, 9)) {
			t.Errorf("next change %s %v", next, ok)
		}
	})
	t.Run("reports a single regime once a permanent change is in the past", func(t *testing.T) {
		t.Parallel()
		p := PlanOf(zone(t, "Asia/Almaty"), utc(2024, 6, 1, 0), bothMax)
		if len(p.Regimes) != 1 || p.Regimes[0].Offset != 5*time.Hour || len(p.Windows) != 0 {
			t.Errorf("plan %+v", p)
		}
	})

	// Regressions.
	t.Run("keeps a past permanent offset change out of the standard offset (#922 / #923)", func(t *testing.T) {
		t.Parallel()
		at := utc(2016, 11, 1, 0)
		if p := PlanOf(zone(t, "Europe/Istanbul"), at, bothMax); p.Regimes[0].Offset != 3*time.Hour {
			t.Errorf("plan %+v", p)
		}
		wantMatches(t, "Europe/Istanbul", at, bothMax)
	})
	t.Run("covers a DST period that began more than 200 days before the sync", func(t *testing.T) {
		t.Parallel()
		for _, z := range []string{"America/New_York", "America/Los_Angeles", "Europe/Berlin", "Africa/Casablanca"} {
			wantMatches(t, z, utc(2026, 10, 1, 12), bothMax)
		}
	})
	t.Run("carries a permanently adopted higher offset instead of claiming the zone has no DST", func(t *testing.T) {
		t.Parallel()
		wantMatches(t, "Europe/Istanbul", utc(2016, 1, 15, 0), bothMax)
		wantMatches(t, "Europe/Istanbul", utc(2016, 6, 1, 0), bothMax)
	})
	t.Run("handles a permanent offset reduction scheduled inside the horizon", func(t *testing.T) {
		t.Parallel()
		for _, at := range []time.Time{almaty, utc(2024, 2, 20, 0), utc(2024, 4, 1, 0)} {
			wantMatches(t, "Asia/Almaty", at, bothMax)
		}
	})
	t.Run("agrees with the zone's true offset across behaviours, dates and list sizes", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			zone string
			year int
		}{
			{"Europe/Berlin", 2026},
			{"Australia/Sydney", 2026},
			{"America/Phoenix", 2026},
			{"Asia/Kolkata", 2026},
			{"Pacific/Chatham", 2026},
			{"Africa/Casablanca", 2022},
			{"Africa/Casablanca", 2026},
		} {
			for _, m := range []time.Month{1, 4, 7, 10} {
				for _, n := range []int{1, 2} {
					wantMatches(t, c.zone, utc(c.year, m, 5, 6), Limits{TimeZones: 2, DSTOffsets: n})
				}
			}
		}
	})
	t.Run("produces lists SetTimeZone and SetDstOffset accept", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			zone string
			at   time.Time
		}{
			{"Europe/Berlin", utc(2026, 1, 10, 0)},
			{"Europe/Berlin", utc(2026, 7, 10, 0)},
			{"Australia/Sydney", utc(2026, 1, 10, 0)},
			{"Asia/Almaty", utc(2024, 1, 10, 0)},
			{"Europe/Istanbul", utc(2016, 1, 10, 0)},
			{"America/Asuncion", utc(2024, 1, 10, 0)},
			{"Africa/Casablanca", utc(2022, 4, 10, 0)},
		} {
			for _, zones := range []int{1, 2} {
				for _, windows := range []int{1, 2, 3} {
					wantAcceptable(t, PlanOf(zone(t, c.zone), c.at, Limits{TimeZones: zones, DSTOffsets: windows}), c.at, zones, windows)
				}
			}
		}
	})
}

// wantAcceptable holds a plan to what the cluster asks of the two lists.
func wantAcceptable(t *testing.T, p Plan, at time.Time, zones, windows int) {
	t.Helper()
	if len(p.Regimes) < 1 || len(p.Regimes) > zones || len(p.Windows) > windows || !p.Regimes[0].From.IsZero() {
		t.Errorf("%d zones, %d windows: %+v", zones, windows, p)
	}
	for i, r := range p.Regimes[1:] {
		if r.From.IsZero() || !r.From.After(p.Regimes[i].From) {
			t.Errorf("regimes out of order: %+v", p.Regimes)
		}
	}
	for i, w := range p.Windows {
		from := w.From
		if from.IsZero() {
			from = at
		}
		if w.Until.IsZero() && i != len(p.Windows)-1 {
			t.Errorf("an endless window before the last: %+v", p.Windows)
		}
		if !w.Until.IsZero() && !w.Until.After(from) {
			t.Errorf("a window ends before it starts: %+v", w)
		}
		if i > 0 && w.From.Before(p.Windows[i-1].Until) {
			t.Errorf("windows overlap: %+v", p.Windows)
		}
	}
}

func TestNextChangeParityMatterjsServer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, zone string
		at, want   time.Time
	}{
		{"finds an imminent seasonal change", "Europe/Berlin", utc(2026, 3, 28, 12), utc(2026, 3, 29, 1)},
		{"finds an imminent permanent change", "Asia/Almaty", utc(2024, 2, 29, 12), utc(2024, 2, 29, 18)},
		{"returns the window end when mid-DST rather than a boundary already passed", "Europe/Berlin", utc(2026, 6, 1, 12), utc(2026, 10, 25, 1)},
		{"returns null for a zone whose offset never changes", "America/Phoenix", jan2026, time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, ok := PlanOf(zone(t, c.zone), c.at, bothMax).NextChange(c.at)
			if ok == c.want.IsZero() || !got.Equal(c.want) {
				t.Errorf("next change %s %v, want %s", got, ok, c.want)
			}
		})
	}
}

// TestPlanOfNewYearIsNoChange: ZoneBounds ends at New Year where the zone's
// rule is evaluated year by year; that is no change of the offset, so
// neither a window nor the next change may name it.
func TestPlanOfNewYearIsNoChange(t *testing.T) {
	t.Parallel()
	loc := zone(t, "Europe/Berlin")
	// Far enough ahead that the zone's transitions come from its rule.
	at := utc(2060, 12, 20, 0)
	if _, end := at.In(loc).ZoneBounds(); !end.Before(utc(2061, 1, 2, 0)) {
		t.Fatalf("the bound is at %s: the case no longer shows anything", end)
	}
	p := PlanOf(loc, at, bothMax)
	if next, ok := p.NextChange(at); !ok || next.Month() != time.March {
		t.Errorf("next change %s, want the one in March", next)
	}
	wantHolds(t, "Europe/Berlin", at, 300*day, bothMax)
}

// TestPlanOfTwoChangesInOneDay: a zone that moves and moves back within a
// day, which a daily sample does not see.
func TestPlanOfTwoChangesInOneDay(t *testing.T) {
	t.Parallel()
	at := utc(2026, 1, 1, 0)
	loc := changing(t, at.Add(30*time.Hour), at.Add(34*time.Hour))
	p := PlanOf(loc, at, bothMax)
	if len(p.Windows) != 2 {
		t.Fatalf("plan %+v", p)
	}
	wantWindow(t, p.Windows[0], time.Hour, at.Add(30*time.Hour), at.Add(34*time.Hour))
}

// changing is a zone at UTC that is an hour ahead between from and until: a
// version 1 zone file (RFC 9636) of two transitions and two types.
func changing(t *testing.T, from, until time.Time) *time.Location {
	t.Helper()
	be := func(v int64) []byte {
		u := uint32(v)
		return []byte{byte(u >> 24), byte(u >> 16), byte(u >> 8), byte(u)}
	} //nolint:gosec // a test instant in range
	b := append([]byte("TZif"), make([]byte, 16)...)
	for _, n := range []int64{0, 0, 0, 2, 2, 4} {
		b = append(b, be(n)...)
	}
	b = append(append(b, be(from.Unix())...), be(until.Unix())...)
	b = append(b, 1, 0)
	b = append(append(b, be(0)...), 0, 0)
	b = append(append(b, be(3600)...), 1, 2)
	b = append(b, 'A', 0, 'B', 0)
	loc, err := time.LoadLocationFromTZData("Test/Changing", b)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}
