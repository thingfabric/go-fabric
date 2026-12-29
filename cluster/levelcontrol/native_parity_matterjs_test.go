// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestStepLevel holds StepLevel to matter.js LevelControlServer.ts:551-558
// stepLogic (current + stepSize * direction) under the transition bounds
// minLevel..maxLevel (:190-200), at 2fc8945be.
func TestStepLevel(t *testing.T) {
	t.Parallel()
	up, down := uint8(lvldef.StepModeUp), uint8(lvldef.StepModeDown)
	for _, c := range []struct {
		current, mode, size, min, want uint8
	}{
		{100, up, 10, 0, 110},
		{100, down, 10, 0, 90},
		{250, up, 10, 0, 254},  // cropped to maxLevel
		{5, down, 10, 0, 0},    // cropped to minLevel 0
		{5, down, 10, 1, 1},    // Lighting: minLevel 1
		{0, up, 0, 1, 1},       // a level below the Lighting minimum is lifted
		{254, up, 255, 0, 254}, // no uint8 overflow
		{200, down, 255, 0, 0}, // no uint8 underflow
		{100, up, 0, 0, 100},   // a zero step stays
		{120, 7, 10, 0, 110},   // any mode but Up steps down, as matter.js's stepLogic (LevelControlServer.ts:551)
	} {
		want := c.want
		if got := levelcontrol.StepLevel(c.current, c.mode, c.size, c.min); got != want {
			t.Errorf("StepLevel(%d, %d, %d, %d) = %d, want %d", c.current, c.mode, c.size, c.min, got, want)
		}
	}
}

// TestCropLevel holds CropLevel to matter.js LevelControlServer.ts:304 /
// :321 cropValueRange(level, minLevel, maxLevel) at 2fc8945be.
func TestCropLevel(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ level, min, want uint8 }{
		{0, 0, 0}, {0, 1, 1}, {1, 1, 1}, {127, 1, 127}, {254, 1, 254}, {255, 0, 254},
	} {
		if got := levelcontrol.CropLevel(c.level, c.min); got != c.want {
			t.Errorf("CropLevel(%d, %d) = %d, want %d", c.level, c.min, got, c.want)
		}
	}
}

// TestTransitionDuration holds TransitionDuration to matter.js
// moveToLevelLogic (a falsy transition time is at once,
// LevelControlServer.ts:395-402) in tenths (transitionTimeOf :994-996), at
// 2fc8945be.
func TestTransitionDuration(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		tenths *uint16
		want   time.Duration
	}{
		{nil, 0},
		{u16(0), 0},
		{u16(1), 100 * time.Millisecond},
		{u16(20), 2 * time.Second},
		{u16(0xFFFE), 6553400 * time.Millisecond},
	} {
		if got := levelcontrol.TransitionDuration(c.tenths); got != c.want {
			t.Errorf("TransitionDuration(%v) = %v, want %v", c.tenths, got, c.want)
		}
	}
}

// TestMoveTransition holds MoveTransition to matter.js Transitions.ts:628
// (distance / changePerMs) in tenths, Math.round (:911-913), a zero rate at
// once (:260), at 2fc8945be.
func TestMoveTransition(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		distance, rate uint8
		want           uint16
	}{
		{154, 10, 154}, // 15.4 s
		{254, 1, 2540}, // the longest a uint8 move can take
		{10, 3, 33},    // 33.33 rounds down
		{1, 4, 3},      // 2.5 rounds half up, as Math.round
		{0, 10, 0},     // already there
		{100, 0, 0},    // a zero rate is at once
		{1, 255, 0},    // 0.039 rounds to at once
		{254, 255, 10}, // 9.96
	} {
		if got := levelcontrol.MoveTransition(c.distance, c.rate); got != c.want {
			t.Errorf("MoveTransition(%d, %d) = %d, want %d", c.distance, c.rate, got, c.want)
		}
	}
}

// rampDevice ramps by itself: a ramp of d > 0 arrives after d. It owns the
// On/Off state too, and switching it on applies the source's OnLevel.
type rampDevice struct {
	mu      sync.Mutex
	level   uint8
	known   bool
	on      bool
	log     []string
	refuse  error
	instant bool // every ramp arrives at once
	src     *levelcontrol.NativeSource
	notify  []func()
	// raw holds the registered callbacks, for a test that notifies under
	// a ctx of its own.
	raw     []func(context.Context)
	arrival *time.Timer
	// honourCtx makes Level answer unknown under an ended ctx, as a
	// per-read provider may.
	honourCtx bool
}

func (d *rampDevice) Level(ctx context.Context) (uint8, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.honourCtx && ctx.Err() != nil {
		return 0, false
	}
	return d.level, d.known
}

func (d *rampDevice) Ramp(_ context.Context, level uint8, dur time.Duration, withOnOff bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refuse != nil {
		return d.refuse
	}
	d.log = append(d.log, fmt.Sprintf("ramp %d %v %t", level, dur, withOnOff))
	if d.arrival != nil {
		d.arrival.Stop()
	}
	if dur == 0 || d.instant {
		d.level, d.known = level, true
		return nil
	}
	d.arrival = time.AfterFunc(dur, func() {
		d.mu.Lock()
		d.level, d.known = level, true
		cbs := slices.Clone(d.notify)
		d.mu.Unlock()
		for _, cb := range cbs {
			cb()
		}
	})
	return nil
}

func (d *rampDevice) Stop(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.log = append(d.log, "stop")
	if d.arrival != nil {
		d.arrival.Stop()
	}
	return nil
}

func (d *rampDevice) OnOff() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.on
}

func (d *rampDevice) SetOnOff(_ context.Context, on bool) error {
	onLevel, has := d.src.OnLevel(context.Background())
	d.mu.Lock()
	defer d.mu.Unlock()
	d.on = on
	if on {
		d.log = append(d.log, "on")
		if has {
			d.level, d.known = onLevel, true
		}
	} else {
		d.log = append(d.log, "off")
	}
	return nil
}

func (d *rampDevice) OnMatterValueChanged(ctxCB func(context.Context)) func() {
	cb := func() { ctxCB(context.Background()) }
	d.mu.Lock()
	d.notify = append(d.notify, cb)
	d.raw = append(d.raw, ctxCB)
	d.mu.Unlock()
	return func() {}
}

func (d *rampDevice) take() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	l := d.log
	d.log = nil
	return l
}

// nativeServer is a LevelControl server on the hand-off path over a
// NativeSource of a device at level, on or off.
func nativeServer(level uint8, on, lighting bool, cfg levelcontrol.NativeConfig) (*levelcontrol.Server, *rampDevice) {
	d := &rampDevice{level: level, known: true, on: on}
	cfg.Lighting = lighting
	d.src = levelcontrol.NewNativeSource(d, d, cfg)
	features := lvldef.FeatureOnOff
	if lighting {
		features |= lvldef.FeatureLighting
	}
	return mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d.src, Features: features})), d
}

func wantLog(t *testing.T, d *rampDevice, want ...string) {
	t.Helper()
	if got := d.take(); !slices.Equal(got, want) {
		t.Errorf("device saw %q, want %q", got, want)
	}
}

// TestNativeSourceCommands drives the plain commands and StopWithOnOff
// through the server and checks the ramp or stop each becomes. Mirrors
// matter.js LevelControlServer.ts moveToLevelLogic :389-406, moveLogic
// :456-473, stepLogic :544-559 and stopLogic :585-599 at 2fc8945be.
func TestNativeSourceCommands(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, d := nativeServer(100, true, true, levelcontrol.NativeConfig{})
	d.instant = true

	steps := []struct {
		name   string
		cmd    datatype.CommandID
		fields any
		want   []string
	}{
		{
			"MoveToLevel over 2 s", lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 150, TransitionTime: nullable(u16(20))},
			[]string{"ramp 150 2s false"},
		},
		{
			"MoveToLevel null time is at once", lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 120, TransitionTime: spec.NullOf[uint16]()},
			[]string{"ramp 120 0s false"},
		},
		{
			"MoveToLevel 0 is cropped to the Lighting minimum", lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 0, TransitionTime: nullable(u16(0))},
			[]string{"ramp 1 0s false"},
		},
		{
			"MoveToLevel to where the device is ramps nothing", lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 1, TransitionTime: nullable(u16(5))},
			nil,
		},
		{
			"Move up at 10/s from 1: 25.3 s", lvldef.CmdMove,
			lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(10))},
			[]string{"ramp 254 25.3s false"},
		},
		{
			"Move down with a null rate is at once", lvldef.CmdMove,
			lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.NullOf[uint8]()},
			[]string{"ramp 1 0s false"},
		},
		{
			"Step up 100 over 4 s", lvldef.CmdStep,
			lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 100, TransitionTime: nullable(u16(40))},
			[]string{"ramp 101 4s false"},
		},
		{
			"Step up cropped arrives sooner: 153 of 200 over 2 s", lvldef.CmdStep,
			lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 200, TransitionTime: nullable(u16(20))},
			[]string{"ramp 254 1.5s false"},
		},
		{
			"Step down with a null time is at once", lvldef.CmdStep,
			lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 4, TransitionTime: spec.NullOf[uint16]()},
			[]string{"ramp 250 0s false"},
		},
		{"Stop", lvldef.CmdStop, lvldef.StopRequest{}, []string{"stop"}},
		{"StopWithOnOff", lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}, []string{"stop"}},
	}
	for _, s := range steps {
		if _, err := srv.MatterInvoke(ctx, s.cmd, forCommand(s.cmd, s.fields)); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got := d.take(); !slices.Equal(got, s.want) {
			t.Errorf("%s: device saw %q, want %q", s.name, got, s.want)
		}
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel); v != uint8(250) {
		t.Errorf("CurrentLevel = %v, want the device's 250", v)
	}
}

// TestNativeSourceExecuteIfOff holds the gate to matter.js
// LevelControlServer.ts:861-863 #optionsAllowExecution at 2fc8945be: while the device
// is off, a plain command runs only with ExecuteIfOff in effect (from the
// attribute or the command's override); StopWithOnOff (:571-580) is not
// gated.
func TestNativeSourceExecuteIfOff(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, d := nativeServer(100, false, false, levelcontrol.NativeConfig{})
	gated := []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 50, TransitionTime: spec.NullOf[uint16]()}},
		{lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()}},
		{lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 5, TransitionTime: spec.NullOf[uint16]()}},
		{lvldef.CmdStop, lvldef.StopRequest{}},
	}
	for _, g := range gated {
		if _, err := srv.MatterInvoke(ctx, g.cmd, forCommand(g.cmd, g.fields)); err != nil {
			t.Fatalf("0x%x: %v", g.cmd, err)
		}
	}
	wantLog(t, d) // all four gated out, reported as success

	// The override lets one command through without touching the
	// attribute.
	ex := levelcontrol.OptionExecuteIfOff
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel,
		lvldef.MoveToLevelRequest{Level: 50, OptionsMask: lvldef.OptionsBitmap(ex), OptionsOverride: lvldef.OptionsBitmap(ex), TransitionTime: spec.NullOf[uint16]()}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, d, "ramp 50 0s false")
	// A mask bit with a clear override closes the gate even when the
	// attribute opens it.
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOptions, uint64(ex)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{OptionsMask: lvldef.OptionsBitmap(ex)}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, d)
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, d, "stop")

	// Ungated: StopWithOnOff with the attribute cleared again.
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOptions, uint64(0)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, d, "stop")

	// With the device on, the plain command runs.
	_ = d.SetOnOff(ctx, true)
	d.take()
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdStep,
		lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 10, TransitionTime: spec.NullOf[uint16]()}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, d, "ramp 40 0s false")
}

// TestNativeSourceOnOffCoupling holds the "with On/Off" coupling to
// matter.js at 2fc8945be (transition, LevelControlServer.ts:611-645;
// couple to #turnOffAtMinLevel, LevelControlServer.ts:661-757): on before
// a ramp whose target lies above the minimum, off once a ramp to the
// minimum has arrived, and a later command cancels a pending switch-off.
// The device of this test applies OnLevel in its own
// SetOnOff, and the ramp's duration is taken from there; matter.js
// applies no OnLevel to a level command's own switch (#reactToOnOffChange,
// LevelControlServer.ts:279-285).
func TestNativeSourceOnOffCoupling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		srv, d := nativeServer(1, false, true, levelcontrol.NativeConfig{OnLevel: u8(51)})

		// MoveWithOnOff up from off: on first (OnLevel 51), then 203 left
		// at 10/s.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveWithOnOff,
			lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(10))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "on", "ramp 254 20.3s false")
		sleep(21 * time.Second)

		// MoveToLevelWithOnOff to the minimum over 1 s: the device stays
		// on while it ramps and goes off once it is there.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff,
			lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: nullable(u16(10))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "ramp 1 1s false")
		sleep(500 * time.Millisecond)
		if !d.OnOff() {
			t.Fatal("switched off before the ramp arrived")
		}
		sleep(time.Second)
		wantLog(t, d, "off")

		// StepWithOnOff down to the minimum when already there and off:
		// no ramp, no switch.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdStepWithOnOff,
			lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeDown, StepSize: 10, TransitionTime: nullable(u16(5))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d)

		// StepWithOnOff up from off: on (OnLevel 51) — the target was taken
		// from the level before the coupling (1 + 20), as in stepLogic
		// (LevelControlServer.ts:558), and the rest of the way at 20 per 2 s.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdStepWithOnOff,
			lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, StepSize: 20, TransitionTime: nullable(u16(20))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "on", "ramp 21 3s false")
		sleep(4 * time.Second)

		// MoveWithOnOff down, then StopWithOnOff part-way: the pending
		// switch-off is dropped with the ramp.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveWithOnOff,
			lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(10))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "ramp 1 2s false")
		sleep(time.Second)
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}); err != nil {
			t.Fatal(err)
		}
		sleep(5 * time.Second)
		wantLog(t, d, "stop")
		if !d.OnOff() {
			t.Error("a stopped ramp switched the device off")
		}

		// The plain commands never couple: MoveToLevel to the minimum
		// leaves the device on.
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "ramp 1 0s false")
		// MoveToLevelWithOnOff to the minimum at once, already there:
		// switched off at once (#coupleOnCommit).
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff,
			lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "off")
	})
}

// TestNativeSourceOwedOffAfterHostSwitchedOff: a "with On/Off" ramp to the
// minimum owes a switch-off, which the device's arrival and the ramp's
// deadline both try to pay at the same instant; when the host has switched
// the device off meanwhile, neither switches it again. The test makes the
// coverage of NativeSource.pay's early return deterministic: whichever of
// the two runs first finds the device off, the other finds the debt paid.
func TestNativeSourceOwedOffAfterHostSwitchedOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		srv, d := nativeServer(100, true, true, levelcontrol.NativeConfig{})
		if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff,
			lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(10))}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "ramp 1 1s false")
		if err := d.SetOnOff(ctx, false); err != nil {
			t.Fatal(err)
		}
		wantLog(t, d, "off")
		sleep(2 * time.Second)
		wantLog(t, d)
		if d.OnOff() {
			t.Error("the device is on after the ramp")
		}
	})
}

// TestNativeSourceAttributesAndRefusals covers the attribute storage, the
// Persist hook, a null level and a device refusal.
func TestNativeSourceAttributesAndRefusals(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var saved []string
	fail := errors.New("flash full")
	var refuse error
	cfg := levelcontrol.NativeConfig{
		Options: levelcontrol.OptionExecuteIfOff,
		OnLevel: u8(80),
		Persist: func(_ context.Context, options uint8, onLevel *uint8) error {
			if refuse != nil {
				return refuse
			}
			s := "null"
			if onLevel != nil {
				s = strconv.Itoa(int(*onLevel))
			}
			saved = append(saved, fmt.Sprintf("%d/%s", options, s))
			return nil
		},
	}
	srv, d := nativeServer(100, true, false, cfg)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOptions); v != levelcontrol.OptionExecuteIfOff {
		t.Errorf("Options = %v, want the configured 1", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel); v != uint8(80) {
		t.Errorf("OnLevel = %v, want the configured 80", v)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, uint64(30)); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOptions, uint64(0)); err != nil {
		t.Fatal(err)
	}
	if want := []string{"1/30", "1/null", "0/null"}; !slices.Equal(saved, want) {
		t.Errorf("persisted %q, want %q", saved, want)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel); v != nil {
		t.Errorf("OnLevel = %v, want null", v)
	}
	refuse = fail
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOnLevel, uint64(9)); !errors.Is(err, fail) {
		t.Errorf("refused persist: %v, want %v", err, fail)
	}
	if _, err := srv.MatterWrite(ctx, lvldef.AttrOptions, uint64(1)); !errors.Is(err, fail) {
		t.Errorf("refused persist: %v, want %v", err, fail)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOnLevel); v != nil {
		t.Errorf("OnLevel after a refused write = %v, want null kept", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOptions); v != uint8(0) {
		t.Errorf("Options after a refused write = %v, want 0 kept", v)
	}

	// A device refusal is the command's failure.
	d.mu.Lock()
	d.refuse = fail
	d.mu.Unlock()
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 3, TransitionTime: spec.NullOf[uint16]()}); !errors.Is(err, fail) {
		t.Errorf("refused ramp: %v, want %v", err, fail)
	}
	// A null level cannot be stepped (matter.js answers Failure before
	// Options, #assertCurrentLevelKnown, LevelControlServer.ts:363-370).
	d.mu.Lock()
	d.refuse, d.known = nil, false
	d.mu.Unlock()
	_, err := srv.MatterInvoke(ctx, lvldef.CmdStep, lvldef.StepRequest{StepSize: 1, TransitionTime: spec.NullOf[uint16]()})
	wantStatus(t, err, contract.StatusFailure)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel); v != nil {
		t.Errorf("CurrentLevel of an unknown level = %v, want null", v)
	}
	d.take()

	// The device's notifier reaches the server.
	fired := 0
	srv.OnMatterValueChanged(func(context.Context) { fired++ })
	d.mu.Lock()
	cbs := slices.Clone(d.notify)
	d.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
	if fired != 1 {
		t.Errorf("notifier fired %d times, want 1", fired)
	}
}

// silentRamp has no notifier and no On/Off cluster beside it.
type silentRamp struct{ log []string }

func (s *silentRamp) Level(context.Context) (uint8, bool) { return 10, true }
func (s *silentRamp) Ramp(_ context.Context, l uint8, d time.Duration, w bool) error {
	s.log = append(s.log, fmt.Sprintf("ramp %d %v %t", l, d, w))
	return nil
}
func (s *silentRamp) Stop(context.Context) error { s.log = append(s.log, "stop"); return nil }

// TestNativeSourceWithoutOnOff: no On/Off cluster means every command
// executes and none couples (matter.js LevelControlServer.ts:862, :834 at
// 2fc8945be).
func TestNativeSourceWithoutOnOff(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	dev := &silentRamp{}
	src := levelcontrol.NewNativeSource(dev, nil, levelcontrol.NativeConfig{})
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: src}))
	srv.OnMatterValueChanged(func(context.Context) {})()
	for _, c := range []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 0, TransitionTime: spec.NullOf[uint16]()}},
		{lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 0, TransitionTime: nullable(u16(3))}},
		{lvldef.CmdStop, lvldef.StopRequest{}},
	} {
		if _, err := srv.MatterInvoke(ctx, c.cmd, forCommand(c.cmd, c.fields)); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"ramp 0 0s false", "ramp 0 300ms false", "stop"}; !slices.Equal(dev.log, want) {
		t.Errorf("device saw %q, want %q", dev.log, want)
	}
}

// TestNativeSourceRatedMoveOnUnknownLevel: a Move with a Rate on a
// device that has reported no level answers FAILURE before Options and
// reaches no ramp — matter.js #assertCurrentLevelKnown in move and
// moveWithOnOff (LevelControlServer.ts:363-370, :418, :439 at 2fc8945be,
// #5097).
func TestNativeSourceRatedMoveOnUnknownLevel(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, c := range []struct {
		name string
		cmd  datatype.CommandID
		req  any
	}{
		{"up", lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: nullable(u8(10))}},
		{"down with on/off", lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(10))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, d := nativeServer(0, true, true, levelcontrol.NativeConfig{})
			d.mu.Lock()
			d.known = false
			d.mu.Unlock()
			_, err := srv.MatterInvoke(ctx, c.cmd, forCommand(c.cmd, c.req))
			var sce im.StatusCodeError
			if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusFailure {
				t.Fatalf("rated Move on an unknown level: %v, want FAILURE", err)
			}
			wantLog(t, d)
		})
	}
}

// TestNativeSourceSettlesBelowMinLevel (#127): a dimmer that reports 0
// after a ramp to the Lighting minimum of 1 still has its owed switch-off
// paid. matter.js decides by the target whether a command turns off
// (`<= this.minLevel` in couple, LevelControlServer.ts:677-679) and then
// switches at exactly the minimum (#turnOffAtMinLevel,
// LevelControlServer.ts:744-757); a native device may land below it.
func TestNativeSourceSettlesBelowMinLevel(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, d := nativeServer(100, true, true, levelcontrol.NativeConfig{})
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(5))}); err != nil {
		t.Fatalf("MoveToLevelWithOnOff: %v", err)
	}
	if !d.OnOff() {
		t.Fatal("switched off before the ramp arrived")
	}
	// The device lands on 0 — its "off" — instead of the 1 it was sent
	// to, and notifies.
	d.mu.Lock()
	if d.arrival != nil {
		d.arrival.Stop()
	}
	d.level = 0
	cbs := slices.Clone(d.notify)
	d.mu.Unlock()
	for _, cb := range cbs {
		cb()
	}
	if d.OnOff() {
		t.Error("OnOff still true after the device reported 0 below MinLevel 1")
	}
}

// moverDevice is a rampDevice that declines Move (a speaker's volume).
type moverDevice struct {
	*rampDevice
	moves int
	last  lvldef.MoveRequest
}

func (m *moverDevice) MoveLevel(_ context.Context, req lvldef.MoveRequest, _ bool) error {
	m.moves++
	m.last = req
	return nil
}

// TestNativeSourceMover (#129): a device implementing NativeMover takes
// Move and MoveWithOnOff itself (matter.js moveLogic override,
// LevelControlServer.ts:456-473 at 2fc8945be) — no ramp, no stop, no coupling; one
// without it ramps to the bound.
func TestNativeSourceMover(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &rampDevice{level: 100, known: true, on: true}
	m := &moverDevice{rampDevice: d}
	d.src = levelcontrol.NewNativeSource(m, d, levelcontrol.NativeConfig{Lighting: true})
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d.src, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	for _, cmd := range []datatype.CommandID{lvldef.CmdMove, lvldef.CmdMoveWithOnOff} {
		if _, err := srv.MatterInvoke(ctx, cmd, forCommand(cmd, lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(u8(10))})); err != nil {
			t.Fatalf("Move %#x through a NativeMover: %v", cmd, err)
		}
	}
	if m.moves != 2 {
		t.Errorf("MoveLevel called %d times, want 2", m.moves)
	}
	// The port takes the generated request (#222), the command's fields as
	// they came: MoveMode Down, Rate 10.
	if want := (lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.Nullable[uint8]{Value: 10}}); m.last != want {
		t.Errorf("MoveLevel got %+v, want %+v", m.last, want)
	}
	wantLog(t, d)
	if !d.OnOff() {
		t.Error("MoveWithOnOff down switched off a device whose mover kept its level")
	}

	plain, pd := nativeServer(100, true, true, levelcontrol.NativeConfig{})
	if _, err := plain.MatterInvoke(ctx, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()}); err != nil {
		t.Fatalf("Move without a NativeMover: %v", err)
	}
	wantLog(t, pd, "ramp 254 0s false")
}

// slowReportDevice takes a ramp but does not change its reported level
// synchronously (a device that confirms after a round trip, with no
// change notifier).
type slowReportDevice struct{ *rampDevice }

func (s *slowReportDevice) Ramp(_ context.Context, level uint8, dur time.Duration, withOnOff bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, fmt.Sprintf("ramp %d %v %t", level, dur, withOnOff))
	return nil
}

// TestNativeSourceImmediateSwitchOff (#129): MoveToLevelWithOnOff to the
// minimum with no transition switches off before the command returns,
// without waiting for the device's report — matter.js sets the target in
// state at once (Transitions.ts:274, :377-380) and couples off on that
// commit (LevelControlServer.ts:744-757, :820), at 2fc8945be.
func TestNativeSourceImmediateSwitchOff(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &rampDevice{level: 100, known: true, on: true}
	s := &slowReportDevice{rampDevice: d}
	d.src = levelcontrol.NewNativeSource(s, d, levelcontrol.NativeConfig{Lighting: true})
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d.src, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(0))}); err != nil {
		t.Fatalf("MoveToLevelWithOnOff(1, 0): %v", err)
	}
	if d.OnOff() {
		t.Error("OnOff still true after an immediate MoveToLevelWithOnOff to MinLevel returned")
	}
	if lvl, _ := d.Level(context.Background()); lvl != 100 {
		t.Fatalf("test device changed its level synchronously (%d)", lvl)
	}
}

// failingOnOff refuses to switch off.
type failingOnOff struct {
	on, both bool // both refuses On as well
}

func (f *failingOnOff) OnOff() bool { return f.on }

func (f *failingOnOff) SetOnOff(_ context.Context, on bool) error {
	if !on || f.both {
		return errors.New("refused")
	}
	f.on = on
	return nil
}

// TestNativeSourceImmediateSwitchOffRefused: the immediate switch-off of
// a "with On/Off" command to MinLevel is the command's result — a refusal
// fails the command, as matter.js's preCommit failing aborts the
// transaction (LevelControlServer.ts:820, #coupleOnCommit :722-736 at
// 2fc8945be).
func TestNativeSourceImmediateSwitchOffRefused(t *testing.T) {
	t.Parallel()
	d := &rampDevice{level: 100, known: true}
	src := levelcontrol.NewNativeSource(d, &failingOnOff{on: true}, levelcontrol.NativeConfig{Lighting: true})
	err := src.MoveToLevelWithOnOff(context.Background(), lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: spec.NullOf[uint16]()})
	if err == nil || !strings.Contains(err.Error(), "switch off") {
		t.Fatalf("refused switch-off: %v, want the switch-off error", err)
	}
}

// switcherDevice writes On/Off and level together (#131).
type switcherDevice struct {
	*rampDevice
	calls []string
}

func (s *switcherDevice) SwitchOn(_ context.Context, level uint8, d time.Duration) error {
	s.calls = append(s.calls, fmt.Sprintf("on %d %v", level, d))
	return nil
}

func (s *switcherDevice) SwitchOff(_ context.Context, d time.Duration) error {
	s.calls = append(s.calls, fmt.Sprintf("off %v", d))
	return nil
}

// TestNativeSourceSwitcher (#131): a NativeSwitcher takes a "with On/Off"
// command that turns the device on as one SwitchOn and one that ends at
// the minimum as one SwitchOff — neither SetOnOff nor Ramp.
func TestNativeSourceSwitcher(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &rampDevice{level: 1, known: true, on: false}
	sw := &switcherDevice{rampDevice: d}
	d.src = levelcontrol.NewNativeSource(sw, d, levelcontrol.NativeConfig{Lighting: true})
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d.src, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 80, TransitionTime: nullable(u16(10))}); err != nil {
		t.Fatalf("MoveToLevelWithOnOff from off: %v", err)
	}
	d.mu.Lock()
	d.on = true
	d.mu.Unlock()
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(5))}); err != nil {
		t.Fatalf("MoveToLevelWithOnOff to the minimum: %v", err)
	}
	if want := []string{"on 80 1s", "off 500ms"}; !slices.Equal(sw.calls, want) {
		t.Errorf("switcher saw %q, want %q", sw.calls, want)
	}
	wantLog(t, d)
}

// TestNativeSourceSettlesAtDeadline (#131): a "with On/Off" ramp to the
// minimum with a duration switches off when the duration has elapsed even
// if the device never reports a level — matter.js's last step
// writes the target itself (Transitions.ts:705-716 at 2fc8945be).
func TestNativeSourceSettlesAtDeadline(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &rampDevice{level: 100, known: true, on: true}
	s := &slowReportDevice{rampDevice: d}
	d.src = levelcontrol.NewNativeSource(s, d, levelcontrol.NativeConfig{Lighting: true})
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: d.src, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	if _, err := srv.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(1))}); err != nil {
		t.Fatalf("MoveToLevelWithOnOff(1, 0.1 s): %v", err)
	}
	if !d.OnOff() {
		t.Fatal("switched off before the ramp's duration elapsed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for d.OnOff() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.OnOff() {
		t.Error("OnOff still true after the ramp's duration on a device that never reported its level")
	}
}

// TestNativeSourceSwitchRefused: a host that refuses the On of a "with On/Off"
// command is not ramped, and the refusal is the command's; so is a
// [lvldef.NativeSwitcher]'s, on and off.
func TestNativeSourceSwitchRefused(t *testing.T) {
	t.Parallel()
	up, down := lvldef.MoveToLevelWithOnOffRequest{Level: 200}, lvldef.MoveToLevelWithOnOffRequest{}
	_, dev := nativeServer(10, false, true, levelcontrol.NativeConfig{})
	src := levelcontrol.NewNativeSource(dev, &failingOnOff{both: true}, levelcontrol.NativeConfig{Lighting: true})
	if err := src.MoveToLevelWithOnOff(t.Context(), up); err == nil {
		t.Error("the refused On was taken")
	}
	wantLog(t, dev)
	for name, tc := range map[string]struct {
		on  bool
		req lvldef.MoveToLevelWithOnOffRequest
	}{"SwitchOn": {false, up}, "SwitchOff": {true, down}} {
		src := levelcontrol.NewNativeSource(refusingSwitcher{dev}, &failingOnOff{on: tc.on}, levelcontrol.NativeConfig{Lighting: true})
		if err := src.MoveToLevelWithOnOff(t.Context(), tc.req); !errors.Is(err, errSwitch) {
			t.Errorf("%s: %v, want the device's refusal", name, err)
		}
		wantLog(t, dev)
	}
}

var errSwitch = errors.New("no switch")

type refusingSwitcher struct{ *rampDevice }

func (refusingSwitcher) SwitchOn(context.Context, uint8, time.Duration) error { return errSwitch }
func (refusingSwitcher) SwitchOff(context.Context, time.Duration) error       { return errSwitch }

// wrappedSource is a host's own LevelSource around the module's.
type wrappedSource struct{ lvldef.LevelSource }

// TestNativeSourceBehindAHostsSource: a host may put the source behind a
// LevelSource of its own; every command and attribute reaches the device as
// without it.
func TestNativeSourceBehindAHostsSource(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
		drive := func(wrap bool) (log []string, options, onLevel any) {
			_, d := nativeServer(100, true, true, levelcontrol.NativeConfig{})
			var src lvldef.LevelSource = d.src
			if wrap {
				src = wrappedSource{d.src}
			}
			srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: src, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
			for _, w := range []struct {
				id datatype.AttributeID
				v  any
			}{{lvldef.AttrOptions, uint8(1)}, {lvldef.AttrOnLevel, uint8(60)}} {
				if _, err := srv.MatterWrite(ctx, w.id, w.v); err != nil {
					t.Errorf("wrapped %v: write 0x%04X: %v", wrap, uint32(w.id), err)
				}
			}
			for _, c := range []struct {
				cmd datatype.CommandID
				req any
			}{
				{lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 40}},
				{lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.ValueOf(uint8(50))}},
				{lvldef.CmdStop, lvldef.StopRequest{}},
				{lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 5}},
				{lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1}},
				{lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, StepSize: 5}},
				{lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.ValueOf(uint8(5))}},
				{lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}},
			} {
				if err := invoke(t, srv, c.cmd, c.req); err != nil {
					t.Errorf("wrapped %v: command 0x%02X: %v", wrap, uint32(c.cmd), err)
				}
			}
			options, _ = srv.MatterRead(ctx, lvldef.AttrOptions)
			onLevel, _ = srv.MatterRead(ctx, lvldef.AttrOnLevel)
			return d.take(), options, onLevel
		}
		log, options, onLevel := drive(false)
		wrapped, wOptions, wOnLevel := drive(true)
		if len(log) < 8 || !slices.Equal(log, wrapped) || options != wOptions || onLevel != wOnLevel || options != uint8(1) || onLevel != uint8(60) {
			t.Errorf("alone %q, Options %v, OnLevel %v; behind a host's source %q, %v, %v", log, options, onLevel, wrapped, wOptions, wOnLevel)
		}
	})
}
