// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
)

// TestTimeSyncReadChangesNothingTheTimerSettles: a LocalTime read answers
// what chip's GetLocalTime answers at that instant but stores, cuts and
// emits nothing; the transition timer, set at MatterStart and after
// SetDSTOffset, settles the passed transition when it fires — DSTTableEmpty
// and the cleared list — and MatterClose stops it.
func TestTimeSyncReadChangesNothingTheTimerSettles(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, rec, clk := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	h := uint64(time.Hour / time.Microsecond)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.ValueOf(epochUs(tsNow) + h)}}}); err != nil {
		t.Fatal(err)
	}
	_, _ = rec.take()
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed after SetDSTOffset, want the transition timer", clk.Pending())
	}
	// The wall clock passes the offset's end; the timer has not fired.
	clk.StepWall(2 * time.Hour)
	if lt, ok := srv.MatterRead(ctx, tsdef.AttrLocalTime); !ok || lt != nil {
		t.Errorf("LocalTime %v after the last DST offset ended, want null", lt)
	}
	if ids, _ := rec.take(); len(ids) != 0 {
		t.Errorf("the read emitted %v, want nothing", ids)
	}
	if dst, _ := srv.MatterRead(ctx, tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 1 {
		t.Errorf("DSTOffset %v after the read, want the list unchanged", dst)
	}
	clk.Advance(time.Hour)
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventDstTableEmpty) {
		t.Errorf("events %v after the timer fired, want DSTTableEmpty", ids)
	}
	if dst, _ := srv.MatterRead(ctx, tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 0 {
		t.Errorf("DSTOffset %v after the timer fired, want it cleared", dst)
	}
	// A new offset with an end arms again; MatterClose stops the timer.
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.ValueOf(epochUs(clk.Now()) + h)}}}); err != nil {
		t.Fatal(err)
	}
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed after the second SetDSTOffset, want 1", clk.Pending())
	}
	if err := srv.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	if clk.Pending() != 0 {
		t.Errorf("%d timers armed after MatterClose, want none", clk.Pending())
	}
}

// TestTimeSyncSetUTCTimeRearmsTheTransition: a SetUTCTime that moves the
// node's UTC past a transition sets the timer at once, and its firing
// emits what the transition owes.
func TestTimeSyncSetUTCTimeRearmsTheTransition(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, rec, clk := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	h := uint64(time.Hour / time.Microsecond)
	start := epochUs(tsNow)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600}, {Offset: 7200, ValidAt: start + 10*h}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{ValidUntil: spec.NullOf[uint64]()}}}); err != nil {
		t.Fatal(err)
	}
	_, _ = rec.take()
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetUtcTime, tsdef.SetUtcTimeRequest{UtcTime: start + 11*h, Granularity: tsdef.GranularityMicrosecondsGranularity}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(0)
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventTimeZoneStatus) {
		t.Errorf("events %v after SetUTCTime passed the zone's validAt, want TimeZoneStatus", ids)
	}
}
