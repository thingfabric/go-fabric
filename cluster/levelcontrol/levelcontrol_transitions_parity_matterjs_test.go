// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2026 Project CHIP Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/spec"
	gddef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// device is a host whose lamp cannot ramp: it applies every level at once
// and notifies, and it owns the On/Off state the engine couples to. Turning
// it on applies OnLevel, as matter.js's LevelControl does on a switch-on
// (handleOnOffChange).
type device struct {
	mu       sync.Mutex
	level    uint8
	known    bool
	options  uint8
	on       bool
	onLevel  *uint8
	notify   []func()
	applied  []uint8
	refuse   error
	switches []bool
	forward  []string // command methods reached; empty under the engine
}

func newDevice(level uint8, on bool) *device { return &device{level: level, known: true, on: on} }

func (d *device) CurrentLevel(context.Context) (uint8, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.level, d.known
}

func (d *device) Options(context.Context) lvldef.OptionsBitmap {
	d.mu.Lock()
	defer d.mu.Unlock()
	return lvldef.OptionsBitmap(d.options)
}

func (d *device) OnLevel(context.Context) (uint8, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.onLevel == nil {
		return 0, false
	}
	return *d.onLevel, true
}

func (d *device) SetOptions(_ context.Context, o lvldef.OptionsBitmap) error {
	d.mu.Lock()
	d.options = uint8(o)
	d.mu.Unlock()
	return nil
}

func (d *device) SetOnLevel(_ context.Context, l *uint8) error {
	d.mu.Lock()
	d.onLevel = l
	d.mu.Unlock()
	return nil
}

func (d *device) MoveToLevel(_ context.Context, generated lvldef.MoveToLevelRequest) error {
	req, _ := levelcontrol.PlainOf(generated).(lvldef.MoveToLevelRequest)
	d.mu.Lock()
	if d.refuse != nil {
		d.mu.Unlock()
		return d.refuse
	}
	if req.TransitionTime.Null || req.TransitionTime.Value != 0 || uint8(req.OptionsMask&req.OptionsOverride)&levelcontrol.OptionExecuteIfOff == 0 {
		d.forward = append(d.forward, "MoveToLevel")
	}
	d.level, d.known = req.Level, true
	d.applied = append(d.applied, req.Level)
	cbs := slices.Clone(d.notify)
	d.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
	return nil
}

func (d *device) record(name string) error {
	d.mu.Lock()
	d.forward = append(d.forward, name)
	d.mu.Unlock()
	return nil
}

func (d *device) MoveToLevelWithOnOff(context.Context, lvldef.MoveToLevelWithOnOffRequest) error {
	return d.record("MoveToLevelWithOnOff")
}
func (d *device) Move(context.Context, lvldef.MoveRequest) error { return d.record("Move") }
func (d *device) MoveWithOnOff(context.Context, lvldef.MoveWithOnOffRequest) error {
	return d.record("MoveWithOnOff")
}
func (d *device) Step(context.Context, lvldef.StepRequest) error { return d.record("Step") }
func (d *device) StepWithOnOff(context.Context, lvldef.StepWithOnOffRequest) error {
	return d.record("StepWithOnOff")
}
func (d *device) Stop(context.Context, lvldef.StopRequest) error { return d.record("Stop") }
func (d *device) StopWithOnOff(context.Context, lvldef.StopWithOnOffRequest) error {
	return d.record("StopWithOnOff")
}

func (d *device) OnMatterValueChanged(ctxCB func(context.Context)) func() {
	cb := func() { ctxCB(context.Background()) }
	d.mu.Lock()
	d.notify = append(d.notify, cb)
	i := len(d.notify) - 1
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		d.notify[i] = func() {}
		d.mu.Unlock()
	}
}

// OnOff and SetOnOff are the On/Off cluster of the endpoint.
func (d *device) OnOff() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.on
}

func (d *device) SetOnOff(_ context.Context, on bool) error {
	d.mu.Lock()
	d.on = on
	d.switches = append(d.switches, on)
	if on && d.onLevel != nil {
		d.level = *d.onLevel
	}
	d.mu.Unlock()
	return nil
}

func (d *device) state() (level uint8, on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.level, d.on
}

// reports collects what a server reports on the wire
// (contract.AttributeReportNotifier), with the value read at report time,
// as a subscription's report would carry it.
type reports struct {
	mu     sync.Mutex
	levels []uint8
	times  []uint16
}

func listen(t *testing.T, srv *levelcontrol.Server) *reports {
	t.Helper()
	return collect(srv, srv.OnAttributeReport)
}

// observe collects what a server tells its change listeners
// (contract.AttributeChangeNotifier, the host's OnChanged).
func observe(t *testing.T, srv *levelcontrol.Server) *reports {
	t.Helper()
	return collect(srv, srv.OnAttributeChange)
}

func collect(srv *levelcontrol.Server, subscribe func(func(context.Context, contract.Change)) func()) *reports {
	r := &reports{}
	subscribe(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		for _, id := range ids {
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
			r.mu.Lock()
			switch id {
			case lvldef.AttrCurrentLevel:
				r.levels = append(r.levels, v.(uint8))
			case lvldef.AttrRemainingTime:
				r.times = append(r.times, v.(uint16))
			}
			r.mu.Unlock()
		}
	})
	return r
}

func (r *reports) snapshot() (levels []uint8, times []uint16) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.levels), slices.Clone(r.times)
}

// engineServer is a Lighting LevelControl server with the engine over d.
func engineServer(d *device, ct levelcontrol.ColorTemperatureCoupling) *levelcontrol.Server {
	return mustServer(levelcontrol.New(levelcontrol.PortConfig{
		Version: versiontest.Profile(),
		Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
		Transitions: &levelcontrol.Transitions{OnOff: d, ColorTemperature: ct},
	}))
}

func invoke(t *testing.T, srv *levelcontrol.Server, cmd datatype.CommandID, fields any) error {
	t.Helper()
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, forCommand(cmd, fields))
	return err
}

func u16(v uint16) *uint16 { return &v }
func u8(v uint8) *uint8    { return &v }

// nullable is a pointer as the nullable request field it stands for: nil
// is null.
func nullable[T any](p *T) spec.Nullable[T] {
	if p == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*p)
}

func level(t *testing.T, srv *levelcontrol.Server) uint8 {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel)
	if !ok || v == nil {
		t.Fatalf("CurrentLevel = %v, %v", v, ok)
	}
	return v.(uint8)
}

func remaining(t *testing.T, srv *levelcontrol.Server) uint16 {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrRemainingTime)
	if !ok {
		t.Fatal("RemainingTime unreadable")
	}
	return v.(uint16)
}

func sleep(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// within reports whether v lies in [lo, hi].
func within(v, lo, hi uint8) bool { return v >= lo && v <= hi }

// TestMoveToLevelTransitionReadsPartWay is the TC-LVL-3.1 step 4 shape
// (Test_TC_LVL_3_1.yaml): MoveToLevel 50 → 200 over 30 s reads 85-115
// after 10 s, 127-173 after 20 s, 170-200 after 30 s and 200 after 35 s.
// Mirrors matter.js LevelControlServer moveToLevelLogic (rate
// (level - current) / TransitionTime * 10).
func TestMoveToLevelTransitionReadsPartWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, true)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(300))}); err != nil {
			t.Fatal(err)
		}
		if got := remaining(t, srv); got != 300 {
			t.Errorf("RemainingTime at the start = %d, want 300", got)
		}
		for _, step := range []struct{ lo, hi uint8 }{{85, 115}, {127, 173}, {170, 200}} {
			sleep(10 * time.Second)
			if l := level(t, srv); !within(l, step.lo, step.hi) {
				t.Errorf("CurrentLevel = %d, want %d to %d", l, step.lo, step.hi)
			}
		}
		sleep(5 * time.Second)
		if l := level(t, srv); l != 200 || remaining(t, srv) != 0 {
			t.Errorf("after the transition: CurrentLevel %d, RemainingTime %d; want 200, 0", l, remaining(t, srv))
		}
		if len(d.forward) != 0 {
			t.Errorf("the engine forwarded commands to the host: %v", d.forward)
		}
	})
}

// TestEveryLevelChangeIsReportedOnce: under the engine each change of
// CurrentLevel — a transition's step as much as a level a command applies
// at once — is one change report, each report of RemainingTime one more,
// and a command adds no report of its own; the bridge advances the
// endpoint's DataVersion once per report. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be (every commit that changed a value advances the version; a
// step writes currentLevel in a commit of its own); the quiet emit's
// advanceVersionFor (ServerBehaviorBacking.ts:261-262) advances only for a
// dynamic property (Datasource.ts:845-854), which currentLevel is not and
// remainingTime is (LevelControlServer.ts:932-948, served from
// Val.properties).
func TestEveryLevelChangeIsReportedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, true)
		srv := engineServer(d, nil)
		r := observe(t, srv)
		reports := countChanges(t, srv)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(300))}); err != nil {
			t.Fatal(err)
		}
		sleep(35 * time.Second)
		levels, times := r.snapshot()
		if len(levels) < 2 || level(t, srv) != 200 {
			t.Fatalf("the transition reported %v, want several steps ending at 200", levels)
		}
		if len(times) == 0 {
			t.Fatal("the transition reported no RemainingTime")
		}
		if got := reports.count(); got != len(levels)+len(times) {
			t.Errorf("%d level changes and %d RemainingTime values came in %d change reports, want one each", len(levels), len(times), got)
		}

		before := reports.count()
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got := reports.count() - before; got != 1 || level(t, srv) != 100 {
			t.Errorf("a MoveToLevel applied at once made %d change reports (level %d), want 1", got, level(t, srv))
		}
	})
}

// TestRemainingTimeIsReportedOnItsOwn: a report of RemainingTime alone —
// at the start of a transition that has not moved CurrentLevel yet, and at
// the Stop that cancels it — is one change report each, for which the
// bridge advances the endpoint's DataVersion once. Mirrors matter.js
// packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-264 at
// 2fc8945be (the quiet observer of a "Q" attribute runs advanceVersionFor
// before it broadcasts), Datasource.ts:845-854 (advanceVersionFor advances
// for a dynamic property) and LevelControlServer.ts:932-948 (remainingTime
// is served from Val.properties, a dynamic property).
func TestRemainingTimeIsReportedOnItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(10, true)
		srv := engineServer(d, nil)
		r := observe(t, srv)
		reports := countChanges(t, srv)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 11, TransitionTime: nullable(u16(60000))}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		levels, times := r.snapshot()
		if len(times) == 0 || remaining(t, srv) == 0 {
			t.Fatalf("the transition's start reported RemainingTime %v (now %d), want a report of a non-zero value", times, remaining(t, srv))
		}
		if got := reports.count(); got != len(levels)+len(times) {
			t.Errorf("the start reported %d levels and %d RemainingTime values in %d change reports, want one each", len(levels), len(times), got)
		}

		before := reports.count()
		if err := invoke(t, srv, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		levelsAfter, timesAfter := r.snapshot()
		newLevels, newTimes := len(levelsAfter)-len(levels), len(timesAfter)-len(times)
		if newTimes == 0 || remaining(t, srv) != 0 {
			t.Fatalf("the Stop reported %d RemainingTime values (now %d), want a report of 0", newTimes, remaining(t, srv))
		}
		if got := reports.count() - before; got != newLevels+newTimes {
			t.Errorf("the Stop reported %d levels and %d RemainingTime values in %d change reports, want one each", newLevels, newTimes, got)
		}
	})
}

// TestImmediateMoveEndsTheRunningTransition: a MoveToLevel with no
// transition time that replaces a running transition ends it as a cancel
// does — RemainingTime reported 0 — as connectedhomeip stops the running
// transition before any new one and sets RemainingTime to 0, reportable
// when the stopped transition was 1 s or longer
// (LevelControlCluster.cpp:351, :731-735, :701-706 at 043d5633; 60 s here);
// matter.js reports it too, where no gradual transition follows the one
// replaced (Transitions.ts:159-173, :190-221 at 2fc8945be).
func TestImmediateMoveEndsTheRunningTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(10, true)
		srv := engineServer(d, nil)
		r := observe(t, srv)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(600))}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if remaining(t, srv) == 0 {
			t.Fatal("no transition runs")
		}
		_, before := r.snapshot()
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		_, times := r.snapshot()
		if remaining(t, srv) != 0 || len(times) == len(before) {
			t.Errorf("RemainingTime %d after the immediate move, reports %v → %v; want 0 and a report of it", remaining(t, srv), before, times)
		}
	})
}

// TestMoveAndStop takes from TC-LVL-4.1 (Test_TC_LVL_4_1.yaml) the Move up at
// 5/s from 50 and from TC-LVL-6.1 (Test_TC_LVL_6_1.yaml) the Stop after 5 s,
// which leaves the level at 64-86; RemainingTime is then 0, which the case
// does not read; Rate 0 is INVALID_COMMAND and moves nothing (matter.js
// #assertRateValue); a null Rate with no DefaultMoveRate moves at once.
func TestMoveAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, true)
		srv := engineServer(d, nil)
		r := listen(t, srv)
		if err := invoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(5))}); err != nil {
			t.Fatal(err)
		}
		sleep(5 * time.Second)
		if err := invoke(t, srv, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
			t.Fatal(err)
		}
		stopped := level(t, srv)
		if !within(stopped, 64, 86) || remaining(t, srv) != 0 {
			t.Fatalf("after Stop: CurrentLevel %d, RemainingTime %d; want 64 to 86, 0", stopped, remaining(t, srv))
		}
		sleep(10 * time.Second)
		if l := level(t, srv); l != stopped {
			t.Errorf("the level moved after Stop: %d → %d", stopped, l)
		}
		if _, times := r.snapshot(); !slices.Equal(times, []uint16{408, 0}) {
			t.Errorf("RemainingTime reports %v, want [408 0] (204 units at 5/s, then the stop)", times)
		}

		err := invoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(0))})
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidCommand {
			t.Errorf("Move with Rate 0 = %v, want INVALID_COMMAND", err)
		}
		if l := level(t, srv); l != stopped {
			t.Errorf("Move with Rate 0 moved the level to %d", l)
		}

		if err := invoke(t, srv, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.NullOf[uint8]()}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != lvldef.LightingLevelMin {
			t.Errorf("Move down without a rate = %d, want MinLevel at once", l)
		}
	})
}

// TestStepTransition is TC-LVL-5.1 (Test_TC_LVL_5_1.yaml): Step up 150 from
// 50 over 30 s reads 85-115, 127-173 and 170-200 every 10 s and 200 at the
// end (matter.js stepLogic, rate stepSize / TransitionTime * 10).
func TestStepTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, true)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 150, TransitionTime: nullable(u16(300))}); err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct{ lo, hi uint8 }{{85, 115}, {127, 173}, {170, 200}} {
			sleep(10 * time.Second)
			if l := level(t, srv); !within(l, step.lo, step.hi) {
				t.Errorf("CurrentLevel = %d, want %d to %d", l, step.lo, step.hi)
			}
		}
		sleep(5 * time.Second)
		if l := level(t, srv); l != 200 {
			t.Errorf("CurrentLevel = %d, want 200", l)
		}
		// A step with TransitionTime 0 or null lands at once; one past the
		// maximum stops at it.
		if err := invoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 100, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != lvldef.LevelMax {
			t.Errorf("CurrentLevel = %d, want %d", l, lvldef.LevelMax)
		}
		if err := invoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 54, TransitionTime: spec.NullOf[uint16]()}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 200 {
			t.Errorf("CurrentLevel = %d, want 200", l)
		}
	})
}

// TestQuieterReportsOfATransition is connectedhomeip's TC_LVL_2_3.py: a
// 10 s MoveToLevelWithOnOff from the minimum reports CurrentLevel at most
// twelve times, rising, ending on the maximum; two MoveToLevel commands
// 5 s apart report RemainingTime three times — ~100, ~150, 0. CurrentLevel
// and RemainingTime carry the "Q" quality (matter.js QuietEvent,
// Transitions #updateRemainingTime).
func TestQuieterReportsOfATransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(1, false)
		srv := engineServer(d, nil)
		r := listen(t, srv)
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 254, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		if _, on := d.state(); !on {
			t.Fatal("MoveToLevelWithOnOff towards on left the device off (matter.js #turnOnForLevel acts at once)")
		}
		sleep(30 * time.Second)
		levels, times := r.snapshot()
		if len(levels) == 0 || len(levels) > 12 || levels[len(levels)-1] != 254 || !slices.IsSorted(levels) {
			t.Errorf("CurrentLevel reports %v: want 1 to 12, rising, ending on 254", levels)
		}
		if !slices.Equal(times, []uint16{100, 0}) {
			t.Errorf("RemainingTime reports %v, want [100 0]", times)
		}

		r.mu.Lock()
		r.levels, r.times = nil, nil
		r.mu.Unlock()
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		sleep(5 * time.Second)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(150))}); err != nil {
			t.Fatal(err)
		}
		sleep(20 * time.Second)
		_, times = r.snapshot()
		if len(times) != 3 || times[0] < 95 || times[0] > 100 || times[1] < 145 || times[1] > 150 || times[2] != 0 {
			t.Errorf("RemainingTime reports %v, want [~100 ~150 0]", times)
		}
	})
}

// TestOnOffCoupling ports matter.js
// packages/node/test/behaviors/level-control/OnOffCouplingTest.ts: a
// "with On/Off" move down that reaches the minimum, or a step down that
// overshoots it, switches the device off; a move down while off stays
// off; a move up while off switches on. LevelControlServerTest.ts
// "transitions to off with correct events": a 4 s MoveToLevelWithOnOff
// to the minimum turns off only once the level is there.
func TestOnOffCoupling(t *testing.T) {
	for name, tc := range map[string]struct {
		level  uint8
		on     bool
		cmd    datatype.CommandID
		fields any
		after  time.Duration
		wantOn bool
		want   uint8
	}{
		"move down reaches the minimum":   {254, true, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(254))}, 2 * time.Second, false, 1},
		"step down overshoots":            {50, true, lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeDown, StepSize: 100, TransitionTime: spec.NullOf[uint16]()}, 0, false, 1},
		"move down while off":             {50, false, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(254))}, 2 * time.Second, false, 1},
		"move up while off":               {50, false, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(254))}, 2 * time.Second, true, 254},
		"MoveToLevel 0 crops to MinLevel": {128, true, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: nullable(u16(0))}, 0, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDevice(tc.level, tc.on)
				srv := engineServer(d, nil)
				if err := invoke(t, srv, tc.cmd, tc.fields); err != nil {
					t.Fatal(err)
				}
				sleep(tc.after)
				if l, on := d.state(); l != tc.want || on != tc.wantOn {
					t.Errorf("level %d on %v, want %d on %v", l, on, tc.want, tc.wantOn)
				}
			})
		})
	}

	synctest.Test(t, func(t *testing.T) {
		d := newDevice(128, true)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(40))}); err != nil {
			t.Fatal(err)
		}
		sleep(3900 * time.Millisecond)
		if l, on := d.state(); l == 1 || !on {
			t.Fatalf("at 3.9 s: level %d on %v; want above the minimum and on", l, on)
		}
		sleep(100 * time.Millisecond)
		if l, on := d.state(); l != 1 || on {
			t.Errorf("at 4 s: level %d on %v; want the minimum and off", l, on)
		}
	})
}

// TestOnLevelOnSwitchOn: a MoveToLevelWithOnOff that switches the device
// on derives its rate from the level the host has after the switch-on.
// The lamp of this test applies OnLevel in its own SetOnOff; the server
// does not, as matter.js applies no OnLevel to the switch a level command
// makes (#reactToOnOffChange, LevelControlServer.ts:279-285 at 2fc8945be).
func TestOnLevelOnSwitchOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(1, false)
		d.onLevel = u8(100)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		if l, on := d.state(); l != 100 || !on {
			t.Fatalf("level %d on %v, want 100 (OnLevel) and on", l, on)
		}
		sleep(5 * time.Second)
		if l := level(t, srv); !within(l, 145, 155) {
			t.Errorf("after 5 s: CurrentLevel %d, want ~150 (100 → 200 in 10 s)", l)
		}
	})
}

// TestExecuteIfOff ports matter.js LevelControlServer #optionsAllowExecution
// and LevelControlServerTest.ts "LevelControl stop": a plain command on an
// off device runs only with ExecuteIfOff in effect; Stop is gated, so a
// transition an override started survives it, StopWithOnOff is not.
func TestExecuteIfOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(1, false)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 120, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 1 {
			t.Fatalf("MoveToLevel on an off device moved the level to %d", l)
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
			Level: 254, TransitionTime: nullable(u16(300)),
			OptionsMask: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff), OptionsOverride: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff),
		}); err != nil {
			t.Fatal(err)
		}
		if remaining(t, srv) == 0 {
			t.Fatal("the ExecuteIfOff override started no transition")
		}
		if err := invoke(t, srv, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
			t.Fatal(err)
		}
		if remaining(t, srv) == 0 {
			t.Error("Stop on an off device ended the transition")
		}
		if err := invoke(t, srv, lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}); err != nil {
			t.Fatal(err)
		}
		if remaining(t, srv) != 0 {
			t.Error("StopWithOnOff on an off device left the transition running")
		}
		// The Options attribute's own ExecuteIfOff lets the plain command
		// run.
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOptions, levelcontrol.OptionExecuteIfOff); err != nil {
			t.Fatal(err)
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 60 {
			t.Errorf("MoveToLevel with Options ExecuteIfOff = %d, want 60", l)
		}
	})
}

// TestColorTemperatureCoupling ports cases of matter.js
// packages/node/test/behaviors/level-control/ColorTemperatureCouplingTest.ts
// against this module's ColorControl server (physical range 153-370, whose
// CoupleColorTempToLevelMinMireds is the physical minimum): the minimum
// level maps to 370 mireds, 128 to 370 - floor((370-153) * 128 / 254) =
// 261; without the option nothing couples; a managed transition couples while
// it runs and at its end. The cases of the reports, of several commands in
// one transaction and of a transaction that holds the colour temperature are
// not ported here.
func TestColorTemperatureCoupling(t *testing.T) {
	newCT := func() *light.ColorControlServer {
		return mustServer(light.New(light.Config{Version: versiontest.Profile(), MinMireds: 153, MaxMireds: 370, InitialMireds: 300}))
	}
	mireds := func(t *testing.T, ct *light.ColorControlServer) uint16 {
		t.Helper()
		v, _ := ct.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007)
		return v.(uint16)
	}
	couple := levelcontrol.OptionCoupleColorTempToLevel
	for name, tc := range map[string]struct {
		options, mask, override uint8
		cmd                     datatype.CommandID
		fields                  any
		want                    uint16
	}{
		"WithOnOff to the minimum":           {couple, 0, 0, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}, 370},
		"to 128":                             {couple, 0, 0, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 128, TransitionTime: spec.NullOf[uint16]()}, 261},
		"step down to 128":                   {couple, 0, 0, lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeDown, StepSize: 126, TransitionTime: spec.NullOf[uint16]()}, 261},
		"plain command":                      {couple, 0, 0, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}, 370},
		"option not set":                     {0, 0, 0, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}, 300},
		"override sets it for one command":   {0, couple, couple, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}, 370},
		"override clears it for one command": {couple, couple, 0, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}, 300},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDevice(254, true)
				d.options = tc.options
				ct := newCT()
				srv := engineServer(d, ct)
				switch f := tc.fields.(type) {
				case lvldef.MoveToLevelRequest:
					f.OptionsMask, f.OptionsOverride = lvldef.OptionsBitmap(tc.mask), lvldef.OptionsBitmap(tc.override)
					tc.fields = f
				case lvldef.MoveToLevelWithOnOffRequest:
					f.OptionsMask, f.OptionsOverride = lvldef.OptionsBitmap(tc.mask), lvldef.OptionsBitmap(tc.override)
					tc.fields = f
				case lvldef.StepWithOnOffRequest:
					f.OptionsMask, f.OptionsOverride = lvldef.OptionsBitmap(tc.mask), lvldef.OptionsBitmap(tc.override)
					tc.fields = f
				}
				if err := invoke(t, srv, tc.cmd, tc.fields); err != nil {
					t.Fatal(err)
				}
				if got := mireds(t, ct); got != tc.want {
					t.Errorf("ColorTemperatureMireds = %d, want %d", got, tc.want)
				}
			})
		})
	}

	t.Run("every step of a managed transition", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := newDevice(254, true)
			d.options = couple
			ct := newCT()
			srv := engineServer(d, ct)
			if err := invoke(t, srv, lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(100))}); err != nil {
				t.Fatal(err)
			}
			sleep(time.Second)
			if m := mireds(t, ct); m <= 153 || m >= 370 {
				t.Errorf("mid-transition ColorTemperatureMireds = %d, want between 153 and 370", m)
			}
			sleep(3 * time.Second)
			if l := level(t, srv); l != 1 || mireds(t, ct) != 370 {
				t.Errorf("at the end: level %d, mireds %d; want 1, 370", l, mireds(t, ct))
			}
		})
	})
}

// TestLightingSurface pins what the Lighting feature adds over a host's
// port: FeatureMap OO|LT, MinLevel 1, RemainingTime, StartUpCurrentLevel
// ("RW VM", stored and reported, applied by the host alone), the
// CoupleColorTempToLevel option, OnLevel constrained to MinLevel..MaxLevel
// (level-control.element.ts).
func TestLightingSurface(t *testing.T) {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := newDevice(50, true)
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); v != uint32(lvldef.FeatureOnOff|lvldef.FeatureLighting) {
		t.Errorf("FeatureMap = %v, want OO|LT", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrMinLevel); v != uint8(1) {
		t.Errorf("MinLevel = %v, want 1", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrRemainingTime); v != uint16(0) {
		t.Errorf("RemainingTime on the hand-off path = %v, want 0", v)
	}
	if !slices.Contains(srv.MatterDescribe().Attributes, lvldef.AttrRemainingTime) || !slices.Contains(srv.MatterDescribe().Attributes, lvldef.AttrStartUpCurrentLevel) {
		t.Errorf("attributes %v lack the LT ones", srv.MatterDescribe().Attributes)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrStartUpCurrentLevel); !ok || v != nil {
		t.Errorf("StartUpCurrentLevel = %v, %v; want null", v, ok)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrStartUpCurrentLevel, uint64(77)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrStartUpCurrentLevel); v != uint8(77) {
		t.Errorf("StartUpCurrentLevel = %v, want 77", v)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrStartUpCurrentLevel, uint64(255)); err == nil {
		t.Error("StartUpCurrentLevel 255 accepted")
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrStartUpCurrentLevel, nil); err != nil {
		t.Error(err)
	}
	if max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[lvldef.AttrStartUpCurrentLevel]) != 4 || max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[lvldef.AttrOnLevel]) != 3 {
		t.Error("StartUpCurrentLevel is RW VM, OnLevel RW VO")
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOptions, levelcontrol.OptionCoupleColorTempToLevel); err != nil {
		t.Errorf("CoupleColorTempToLevel refused under LT: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOptions); v != levelcontrol.OptionCoupleColorTempToLevel {
		t.Errorf("Options = %v, want the coupling bit readable", v)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, uint8(0)); err == nil {
		t.Error("OnLevel 0 accepted under LT (constraint minLevel to maxLevel)")
	}
	if len(srv.MatterDescribe().SelfReported) != 0 || !slices.Equal(srv.MatterDescribe().Reportable, []datatype.AttributeID{lvldef.AttrCurrentLevel}) {
		t.Error("the hand-off path reports CurrentLevel through the host notifier")
	}

	plain := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d}))
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrRemainingTime); ok {
		t.Error("RemainingTime served without LT")
	}
	if _, err := plain.MatterWrite(ctx, lvldef.AttrStartUpCurrentLevel, uint64(1)); err == nil {
		t.Error("StartUpCurrentLevel written without LT")
	}

	eng := engineServer(d, nil)
	if !slices.Equal(eng.MatterDescribe().SelfReported, []datatype.AttributeID{lvldef.AttrCurrentLevel, lvldef.AttrRemainingTime}) || len(eng.MatterDescribe().Reportable) != 0 {
		t.Errorf("under the engine the server reports CurrentLevel and RemainingTime itself: %v / %v",
			eng.MatterDescribe().SelfReported, eng.MatterDescribe().Reportable)
	}
	called := false
	eng.OnMatterValueChanged(func(context.Context) { called = true })()
	if called {
		t.Error("the host-notifier hop fired under the engine")
	}
}

// TestHostChangeIsReported: under the engine a level the device changed
// by itself is reported through the server, by the quieter rules.
func TestHostChangeIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, true)
		srv := engineServer(d, nil)
		r := listen(t, srv)
		zero := uint16(0)
		_ = d.MoveToLevel(context.Background(), lvldef.MoveToLevelRequest{Level: 80, TransitionTime: spec.ValueOf(zero), OptionsMask: 1, OptionsOverride: 1})
		if levels, _ := r.snapshot(); !slices.Equal(levels, []uint8{80}) {
			t.Errorf("CurrentLevel reports %v, want [80]", levels)
		}
	})
}

// TestQuiesceAndRefusal: MatterClose stops a transition where it is,
// silently; a host that refuses a step ends the transition; a null
// CurrentLevel cannot be stepped from (Status.Failure, matter.js
// #assertCurrentLevelKnown).
func TestQuiesceAndRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(1, true)
		srv := engineServer(d, nil)
		r := listen(t, srv)
		_ = invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 254, TransitionTime: nullable(u16(100))})
		sleep(2 * time.Second)
		_ = srv.MatterClose(context.Background())
		at := level(t, srv)
		sleep(time.Minute)
		if level(t, srv) != at || remaining(t, srv) != 0 {
			t.Error("the transition ran on after MatterClose")
		}
		if _, times := r.snapshot(); !slices.Equal(times, []uint16{100}) {
			t.Errorf("RemainingTime reports %v, want [100]: quiescing reports nothing", times)
		}

		_ = invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(100))})
		d.mu.Lock()
		d.refuse = errors.New("lamp gone")
		d.mu.Unlock()
		sleep(time.Second)
		if remaining(t, srv) != 0 {
			t.Error("a refused step left the transition running")
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 5, TransitionTime: nullable(u16(0))}); err == nil {
			t.Error("an immediate MoveToLevel the host refused reported success")
		}

		d.mu.Lock()
		d.known = false
		d.mu.Unlock()
		err := invoke(t, srv, lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 1, TransitionTime: spec.NullOf[uint16]()})
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure {
			t.Errorf("Step from a null level = %v, want FAILURE", err)
		}
	})
}

// TestStepMoveAndStartup ports matter.js
// packages/node/test/behaviors/level-control/LevelControlServerTest.ts
// describe "LevelControl step, move and startup" (at 2fc8945be, #5097) by
// meaning: StepSize 0 answers INVALID_COMMAND and a null CurrentLevel
// answers Move, MoveWithOnOff, Step and StepWithOnOff with FAILURE, both
// before Options (#assertStepSize LevelControlServer.ts:350-354, #assertCurrentLevelKnown
// :363-370); a MoveToLevel with a transition time at a null level sets the
// level at once (transition :622-625); CurrentLevel is limited to
// MinLevel..MaxLevel at start-up, a null one stays null
// (#limitCurrentLevelToRange :255-268).
func TestStepMoveAndStartup(t *testing.T) {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	off := &notifyingOnOff{}
	for _, cmd := range []struct {
		name string
		id   datatype.CommandID
		req  any
	}{
		{"Step", lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, TransitionTime: nullable(u16(10))}},
		{"StepWithOnOff", lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, TransitionTime: nullable(u16(10))}},
	} {
		srv := heldOn(t, lvldef.FeatureOnOff|lvldef.FeatureLighting, 50, off, nil)
		var sce im.StatusCodeError
		if _, err := srv.MatterInvoke(ctx, cmd.id, forCommand(cmd.id, cmd.req)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidCommand {
			t.Errorf("rejects StepSize 0 on %s with INVALID_COMMAND while the device is off: %v", cmd.name, err)
		}
	}
	for _, cmd := range []struct {
		name string
		id   datatype.CommandID
		req  any
	}{
		{"Move", lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(10))}},
		{"MoveWithOnOff", lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(10))}},
		{"Step", lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 10, TransitionTime: nullable(u16(10))}},
		{"StepWithOnOff", lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, StepSize: 10, TransitionTime: nullable(u16(10))}},
	} {
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, OnOff: off}))
		var sce im.StatusCodeError
		if _, err := srv.MatterInvoke(ctx, cmd.id, forCommand(cmd.id, cmd.req)); !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure {
			t.Errorf("answers %s with FAILURE while CurrentLevel is null even if the options check would skip it: %v", cmd.name, err)
		}
	}
	for _, managed := range []bool{false, true} {
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting, ManageTransitions: managed}))
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100, TransitionTime: nullable(u16(10))}); err != nil {
			t.Errorf("managed %v: MoveToLevel at a null level = %v", managed, err)
		}
		if l := level(t, srv); l != 100 {
			t.Errorf("sets the level at once on MoveToLevel with a transition time while CurrentLevel is null (managed %v): %d", managed, l)
		}
		_ = srv.MatterClose(context.Background())
	}
	for _, tc := range []struct {
		name     string
		features lvldef.Feature
		level    *uint8
		boot     gddef.BootReasonEnum
		want     any
	}{
		{"limits a retained CurrentLevel of 0 to MinLevel at startup", lvldef.FeatureLighting, u8(0), 0, uint8(1)},
		{"limits CurrentLevel to MinLevel after an OTA reboot, without applying StartUpCurrentLevel", lvldef.FeatureLighting, u8(0), gddef.BootReasonSoftwareUpdateCompleted, uint8(1)},
		{"limits a retained CurrentLevel to MaxLevel without the Lighting feature", 0, u8(255), 0, uint8(254)},
		{"keeps a null CurrentLevel at startup", lvldef.FeatureLighting, nil, 0, nil},
	} {
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: tc.features, CurrentLevel: tc.level, BootReason: tc.boot}))
		if got, _ := srv.MatterRead(ctx, lvldef.AttrCurrentLevel); got != tc.want {
			t.Errorf("%s: CurrentLevel %v, want %v", tc.name, got, tc.want)
		}
	}
}
