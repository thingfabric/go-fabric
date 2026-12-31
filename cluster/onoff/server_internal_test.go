// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package onoff

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
)

// raceClock is the test clock, a [clocktest.Fake], that also keeps the
// last callback armed so the test can run it by hand after its timer has
// been stopped — the race a wall-clock timer has when the callback is
// already due as the timer stops, which the Fake (a stopped timer never
// fires) cannot produce on its own.
type raceClock struct {
	*clocktest.Fake
	f func()
}

func newRaceClock() *raceClock { return &raceClock{Fake: clocktest.New(time.Unix(0, 0))} }

func (c *raceClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.f = f
	return c.Fake.AfterFunc(d, f)
}

// TestTickHoldsAt0xFFFF reaches the hold branches of both ticks
// (OnOffServer.ts:241-245, :311-315), which a write to 0xFFFF pre-empts
// by stopping the timer at once (:72-85): a tick that still finds the
// hold value stops its timer and changes nothing.
func TestTickHoldsAt0xFFFF(t *testing.T) {
	t.Parallel()
	s, err := New(Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: clocktest.New(time.Unix(0, 0)), Initial: onoffdef.Patch{
		OnOff:       new(true),
		OnTime:      new(uint16(hold)),
		OffWaitTime: new(uint16(hold)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	var running bool
	var st state
	_ = s.queued(context.Background(), false, func() error {
		s.timedOn.running, s.delayedOff.running = true, true
		s.timedOnTick(context.Background(), 1)
		s.delayedOffTick(context.Background(), 1)
		running = s.timedOn.running || s.delayedOff.running
		st = s.load()
		return nil
	})
	if running {
		t.Error("a tick at 0xFFFF left its timer running")
	}
	if st.onTime != hold || st.offWaitTime != hold || !st.onOff {
		t.Errorf("state moved: %+v", st)
	}
}

// TestStaleTickDoesNothing: a callback that runs after its timer stopped
// changes nothing.
func TestStaleTickDoesNothing(t *testing.T) {
	t.Parallel()
	rc := newRaceClock()
	s, err := New(Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: rc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MatterInvoke(contract.WithSubject(t.Context(), contract.InternalSubject()), onoffdef.CmdOnWithTimedOff, timedOffReq(50)); err != nil {
		t.Fatal(err)
	}
	stale := rc.f
	_ = s.MatterClose(context.Background())
	stale()
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); v != uint16(50) {
		t.Errorf("OnTime %v after a stale tick", v)
	}
}

func timedOffReq(onTime uint16) any {
	return onoffdef.OnWithTimedOffRequest{OnTime: onTime}
}

// TestDelayedSceneApplyStaleRun: a delayed scene apply whose timer was
// already due as a change of OnOff dropped it (OnOffServer.ts:63,
// :292-296) changes nothing when it runs.
func TestDelayedSceneApplyStaleRun(t *testing.T) {
	t.Parallel()
	rc := newRaceClock()
	s, err := New(Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting, TimeSource: rc})
	if err != nil {
		t.Fatal(err)
	}
	s.MatterApplySceneValues(t.Context(), map[datatype.AttributeID]uint64{onoffdef.AttrOnOff: 1}, 500)
	due := rc.f
	s.Set(context.Background(), true) // drops the pending value
	s.Set(context.Background(), false)
	due()
	if s.OnOff() {
		t.Fatal("a dropped scene apply turned the server on")
	}
}
