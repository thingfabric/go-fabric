// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package onoff_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// reported is a lighting server at a version with what it reports of OnTime
// and OffWaitTime, oldest first, and how often it changed either.
type reported struct {
	*onoff.Server
	clock   *fakeClock
	values  map[datatype.AttributeID][]uint16
	changes int
}

func newReported(t *testing.T, line string) *reported {
	t.Helper()
	r := &reported{clock: newFakeClock(), values: map[datatype.AttributeID][]uint16{}}
	srv, err := onoff.New(onoff.Config{Version: versiontest.Of(line), Features: onoffdef.FeatureLighting, TimeSource: r.clock})
	if err != nil {
		t.Fatal(err)
	}
	r.Server = srv
	timed := func(change contract.Change) []datatype.AttributeID {
		return slices.DeleteFunc(change.Attributes, func(id datatype.AttributeID) bool {
			return id != onoffdef.AttrOnTime && id != onoffdef.AttrOffWaitTime
		})
	}
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { r.changes += len(timed(change)) })
	srv.OnAttributeReport(func(ctx context.Context, change contract.Change) {
		for _, id := range timed(change) {
			v, _ := srv.MatterRead(ctx, id)
			r.values[id] = append(r.values[id], v.(uint16))
		}
	})
	return r
}

func (r *reported) timedOff(t *testing.T, onTime, offWait uint16) {
	t.Helper()
	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	if _, err := r.MatterInvoke(ctx, onoffdef.CmdOnWithTimedOff, onoffdef.OnWithTimedOffRequest{OnTime: onTime, OffWaitTime: offWait}); err != nil {
		t.Fatal(err)
	}
}

func (r *reported) wait(d time.Duration) {
	for range d / (100 * time.Millisecond) {
		r.clock.Advance(100 * time.Millisecond)
	}
}

// TestTimeReportsByVersion is the sequence of connectedhomeip
// src/python_testing/TC_OO_2_8.py at 043d5633: at Matter 1.7 the two times are
// reported three times each, when a command moves them by more than a second
// and when the countdown ends. At 1.6 every step is.
func TestTimeReportsByVersion(t *testing.T) {
	t.Parallel()
	run := func(line string) *reported {
		r := newReported(t, line)
		r.timedOff(t, 5, 5)
		r.timedOff(t, 100, 20)
		r.wait(5 * time.Second)
		r.timedOff(t, 150, 100)
		r.wait(20 * time.Second)
		return r
	}
	next := run("1.7")
	for id, want := range map[datatype.AttributeID][]uint16{onoffdef.AttrOnTime: {100, 150, 0}, onoffdef.AttrOffWaitTime: {20, 100, 0}} {
		if got := next.values[id]; !slices.Equal(got, want) {
			t.Errorf("1.7 reports attribute 0x%04X as %v, want %v", id, got, want)
		}
	}
	now := run("1.6")
	if reports := len(now.values[onoffdef.AttrOnTime]) + len(now.values[onoffdef.AttrOffWaitTime]); reports != now.changes || reports < 200 {
		t.Errorf("1.6 reports %d of %d changes, want every one", reports, now.changes)
	}
	if next.changes != now.changes {
		t.Errorf("a host sees %d changes at 1.7 and %d at 1.6", next.changes, now.changes)
	}
}

// TestTimeReportSteps: at 1.7 a command's step of ten is not reported and one
// of eleven is, downwards as well, a delayed off's countdown is reported at its
// end, and a controller's write and the host's own value always are.
func TestTimeReportSteps(t *testing.T) {
	t.Parallel()
	r := newReported(t, "1.7")
	peer := contract.WithSubject(t.Context(), contract.InternalSubject())
	expect := func(what string, id datatype.AttributeID, want ...uint16) {
		t.Helper()
		if got := r.values[id]; !slices.Equal(got, want) {
			t.Errorf("%s: reported %v, want %v", what, got, want)
		}
		clear(r.values)
	}
	r.timedOff(t, 10, 0)
	expect("a step of ten", onoffdef.AttrOnTime)
	r.timedOff(t, 21, 30)
	expect("a step of eleven", onoffdef.AttrOnTime, 21)
	if _, err := r.MatterInvoke(peer, onoffdef.CmdOff, onoffdef.OffRequest{}); err != nil {
		t.Fatal(err)
	}
	expect("Off", onoffdef.AttrOnTime, 0)
	r.timedOff(t, 0, 25)
	expect("five less while off", onoffdef.AttrOffWaitTime)
	r.timedOff(t, 0, 8)
	expect("seventeen less while off", onoffdef.AttrOffWaitTime, 8)
	r.wait(time.Second)
	expect("the countdown while off", onoffdef.AttrOffWaitTime, 0)

	if _, err := r.MatterWrite(peer, onoffdef.AttrOnTime, uint16(3)); err != nil {
		t.Fatal(err)
	}
	expect("a write of three", onoffdef.AttrOnTime, 3)
	if err := r.SetAttributes(t.Context(), onoffdef.Patch{OnTime: new(uint16(4))}); err != nil {
		t.Fatal(err)
	}
	expect("the host's four", onoffdef.AttrOnTime, 4)
}

// TestLateTickIsNoCommand: a tick that comes late and moves the time by more
// than a command's step is the countdown's, and not reported at 1.7.
func TestLateTickIsNoCommand(t *testing.T) {
	t.Parallel()
	r := newReported(t, "1.7")
	r.timedOff(t, 100, 0)
	clear(r.values)
	r.clock.Advance(3 * time.Second)
	if v, _ := r.MatterRead(t.Context(), onoffdef.AttrOnTime); v != uint16(70) || len(r.values) != 0 {
		t.Errorf("OnTime %v, reported %v; want 70 and nothing", v, r.values)
	}
}
