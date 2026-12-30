// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package light_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// colorSink records every colour the server pushes.
type colorSink struct {
	mu     sync.Mutex
	colors []ccdef.Color
	err    error
}

func (c *colorSink) SetColor(_ context.Context, col ccdef.Color) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.colors = append(c.colors, col)
	return nil
}

func (c *colorSink) last() ccdef.Color {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.colors) == 0 {
		return ccdef.Color{}
	}
	return c.colors[len(c.colors)-1]
}

// reportLog collects the reports of chosen attributes with the value read
// at report time and the time since the start, as a subscription sees
// them.
type reportLog struct {
	mu      sync.Mutex
	start   time.Time
	entries []report
}

type report struct {
	attr  datatype.AttributeID
	value uint64
	at    time.Duration
}

func watch(srv *light.ColorControlServer, attrs ...datatype.AttributeID) *reportLog {
	r := &reportLog{start: time.Now()}
	srv.OnAttributeReport(func(_ context.Context, change contract.Change) { // the wire's view
		ids := change.Attributes
		for _, id := range ids {
			if !slices.Contains(attrs, id) {
				continue
			}
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
			var n uint64
			switch x := v.(type) {
			case uint8:
				n = uint64(x)
			case uint16:
				n = uint64(x)
			}
			r.mu.Lock()
			r.entries = append(r.entries, report{id, n, time.Since(r.start)})
			r.mu.Unlock()
		}
	})
	return r
}

func (r *reportLog) values(attr datatype.AttributeID) []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []uint64
	for _, e := range r.entries {
		if e.attr == attr {
			out = append(out, e.value)
		}
	}
	return out
}

// colorLight is matter.js ColorControlServerTest's colorLightState: every
// feature, CT 153..370, in the hue and saturation mode, ExecuteIfOff set,
// transitions managed.
func colorLight(t *testing.T, features ccdef.Feature, managed bool) *light.ColorControlServer {
	t.Helper()
	mode := light.ColorModeHueSaturation
	if features&ccdef.FeatureHueSaturation == 0 {
		mode = light.ColorModeXY
	}
	srv, err := light.New(light.Config{
		Version:  versiontest.Profile(),
		Features: features, MinMireds: 153, MaxMireds: 370, InitialMireds: 250,
		InitialColorMode: &mode, ManageTransitions: managed, OnOff: &onOff{on: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrOptions, uint64(1)); err != nil {
		t.Fatal(err)
	}
	return srv
}

func invoke(t *testing.T, srv *light.ColorControlServer, cmd datatype.CommandID, fields any) {
	t.Helper()
	if _, err := invokeWire(context.Background(), srv, cmd, fields); err != nil {
		t.Fatalf("command 0x%02X: %v", cmd, err)
	}
}

func read(t *testing.T, srv *light.ColorControlServer, attr datatype.AttributeID) uint64 {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("0x%04X not served", attr)
	}
	switch x := v.(type) {
	case uint8:
		return uint64(x)
	case uint16:
		return uint64(x)
	}
	t.Fatalf("0x%04X reads %T", attr, v)
	return 0
}

// TestHueTransitionsDownwardsWithQuietReports ports matter.js
// ColorControlServerTest "transitions cyclic hue downwards with correct
// events" (at 2fc8945be): from hue 128, MoveToHue 129 Down over 6 s
// travels 254 the long way round, about 42 a second; CurrentHue reports at
// most once a second and its last value at the end, RemainingTime 60 then
// 0.
func TestHueTransitionsDownwardsWithQuietReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, allColorFeatures, true)
		invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 128}) // "Startup": hue 128 at once
		r := watch(srv, ccdef.AttrCurrentHue, ccdef.AttrRemainingTime)
		invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 129, Direction: ccdef.DirectionDown, TransitionTime: 60})
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{60, 0}) {
			t.Errorf("RemainingTime reports %v, want [60 0]", got)
		}
		// matter.js: 90, 48, 5, 218, 176, 133 a second apart, then 129 —
		// the values of the steps 100 ms before each second on its mock
		// clock. Here the quieter's one-second timer and a step fall on
		// the same instant of the bubble's clock, and which runs first is
		// not fixed, so a report carries the value of that step or of the
		// one before (~4 further round the wheel), and the report at 6 s
		// may already carry the end value (consecutive equal reports
		// collapse to one).
		hues := slices.Compact(r.values(ccdef.AttrCurrentHue))
		want := []uint64{90, 48, 5, 218, 176, 133, 129}
		if len(hues) == len(want)-1 {
			want = slices.Delete(want, 5, 6)
		}
		if len(hues) != len(want) || hues[len(hues)-1] != 129 {
			t.Fatalf("CurrentHue reports %v, want like %v ending at 129", hues, want)
		}
		for i := range want {
			d := (int(want[i]) - int(hues[i]) + 255) % 255 // the wheel's 255 values
			if d > 5 {
				t.Errorf("CurrentHue report %d = %d, matter.js %d", i, hues[i], want[i])
			}
		}
		if read(t, srv, ccdef.AttrCurrentHue) != 129 || read(t, srv, ccdef.AttrRemainingTime) != 0 {
			t.Error("the transition did not end at hue 129")
		}
	})
}

// TestRemainingTimeOnStops ports cases of matter.js ColorControlServerTest
// "ColorControl stop": StopMoveStep and MoveColor with both rates 0 report
// RemainingTime 0 once, however many transitions they end; a command that
// switches the mode reports only the new remaining time. The row of the
// immediate move is this module's own.
func TestRemainingTimeOnStops(t *testing.T) {
	cases := []struct {
		name     string
		features ccdef.Feature
		run      func(t *testing.T, srv *light.ColorControlServer)
		want     []uint64
	}{
		{"StopMoveStep after MoveToColorTemperature", allColorFeatures, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
		}, []uint64{100, 0}},
		{"StopMoveStep ends several transitions", allColorFeatures, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 200, Direction: ccdef.DirectionUp, TransitionTime: 200})
			invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
		}, []uint64{200, 0}},
		{"MoveColor with zero rates", allColorFeatures, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 32768, ColorY: 19660, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{})
		}, []uint64{100, 0}},
		{"StopMoveStep without the ColorLoop feature", allColorFeatures &^ ccdef.FeatureColorLoop, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
		}, []uint64{100, 0}},
		// An immediate move ends the running transition as a cancel does, as
		// connectedhomeip's level cluster (LevelControlCluster.cpp:351,
		// :731-735, :701-706 at 043d5633: 0, reportable for a transition of 1 s
		// or longer — 10 s here). matter.js reports 0 as well, at the end of
		// the command's transaction (#reportCommandEnd, Transitions.ts:215-221
		// at 2fc8945be).
		{"an immediate move replaces a running one", allColorFeatures, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300})
		}, []uint64{100, 0}},
		{"a mode switch reports only the new remaining time", allColorFeatures, func(t *testing.T, srv *light.ColorControlServer) {
			t.Helper()
			invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 200, Direction: ccdef.DirectionUp, TransitionTime: 200})
			invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 370, TransitionTime: 100})
			if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeColorTemperature) {
				t.Error("ColorMode did not switch to the colour temperature")
			}
		}, []uint64{200, 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := colorLight(t, tc.features, true)
				r := watch(srv, ccdef.AttrRemainingTime)
				tc.run(t, srv)
				synctest.Wait()
				if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, tc.want) {
					t.Errorf("RemainingTime reports %v, want %v", got, tc.want)
				}
				_ = srv.MatterClose(context.Background())
			})
		})
	}
}

// TestStopMoveStepLeavesTheColorLoop ports "stops the saturation, reports
// zero and keeps a color loop running on StopMoveStep" (ColorControlServerTest.ts
// at 2fc8945be): the loop survives StopMoveStep; RemainingTime reports 0,
// as the loop has no end.
func TestStopMoveStepLeavesTheColorLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, allColorFeatures, true)
		r := watch(srv, ccdef.AttrRemainingTime)
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
			UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionActivateFromEnhancedCurrentHue,
			Direction: ccdef.ColorLoopDirectionIncrement, Time: 25,
		})
		invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 254, TransitionTime: 100})
		invoke(t, srv, ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{})
		synctest.Wait()
		if got := r.values(ccdef.AttrRemainingTime); !slices.Equal(got, []uint64{100, 0}) {
			t.Errorf("RemainingTime reports %v, want [100 0]", got)
		}
		if read(t, srv, ccdef.AttrColorLoopActive) != 1 {
			t.Fatal("StopMoveStep ended the colour loop")
		}
		before := read(t, srv, ccdef.AttrEnhancedCurrentHue)
		time.Sleep(time.Second)
		synctest.Wait()
		if read(t, srv, ccdef.AttrEnhancedCurrentHue) == before {
			t.Error("the enhanced hue stopped looping")
		}
		_ = srv.MatterClose(context.Background())
	})
}

// TestRemainingTimeOfAHueTransition ports matter.js RemainingTimeTest:
// MoveToHue 200 Up over 15 s reads a remaining time part-way and 0 at the
// end.
func TestRemainingTimeOfAHueTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, ccdef.FeatureHueSaturation|ccdef.FeatureXy|ccdef.FeatureColorTemperature, true)
		invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 200, Direction: ccdef.DirectionUp, TransitionTime: 150})
		time.Sleep(time.Second)
		if read(t, srv, ccdef.AttrRemainingTime) == 0 {
			t.Error("no remaining time part-way")
		}
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if read(t, srv, ccdef.AttrRemainingTime) != 0 || read(t, srv, ccdef.AttrCurrentHue) != 200 {
			t.Error("the transition did not end at 200")
		}
	})
}

// TestXYCommands: MoveToColor, MoveColor and StepColor as matter.js runs
// them on the engine — MoveToColor reads part-way and ends at its target,
// which reaches the ColorWriter in the XY mode, MoveColor moves at its rates
// to the bound in their direction, StepColor steps from the current x / y,
// both step sizes 0 are INVALID_COMMAND.
func TestXYCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, ccdef.FeatureXy|ccdef.FeatureColorTemperature, true)
		sink := &colorSink{}
		srv.SetColorWriter(sink)
		invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 40000, ColorY: 20000, TransitionTime: 100})
		if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeXY) || read(t, srv, ccdef.AttrEnhancedColorMode) != uint64(light.ColorModeXY) {
			t.Fatal("MoveToColor did not switch to the XY mode")
		}
		time.Sleep(5 * time.Second)
		if x := read(t, srv, ccdef.AttrCurrentX); x <= 24939 || x >= 40000 {
			t.Errorf("CurrentX %d part-way, want between start and 40000", x)
		}
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if c := sink.last(); c.X != 40000 || c.Y != 20000 || c.Mode != light.ColorModeXY {
			t.Errorf("the ColorWriter's last colour %+v, want x 40000 y 20000 in XY", c)
		}

		invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: 10000, RateY: -5000})
		time.Sleep(3 * time.Second)
		synctest.Wait()
		// y moves 5000 a second. x reaches its bound at 2.528 s, on a step
		// of its own (the timer lands on a transition's end), so y's later
		// steps fall 28 ms past each tenth and the last before 3 s is at
		// 2.928 s: y = 20000 - 5000 * 2.928 = 5360.
		if x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY); x != 0xFEFF || y != 5360 {
			t.Errorf("after MoveColor x %d y %d; x stops at 65279, y moves 5000/s from 20000", x, y)
		}
		invoke(t, srv, ccdef.CmdMoveColor, ccdef.MoveColorRequest{})
		synctest.Wait()
		y := read(t, srv, ccdef.AttrCurrentY)
		time.Sleep(time.Second)
		synctest.Wait()
		if read(t, srv, ccdef.AttrCurrentY) != y {
			t.Error("MoveColor with both rates 0 did not stop y")
		}

		invoke(t, srv, ccdef.CmdStepColor, ccdef.StepColorRequest{StepX: -1000, StepY: 300})
		if x, y2 := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY); x != 0xFEFF-1000 || y2 != y+300 {
			t.Errorf("StepColor at once: x %d y %d", x, y2)
		}
		_, err := invokeWire(context.Background(), srv, ccdef.CmdStepColor, ccdef.StepColorRequest{})
		if !statusIs(err, contract.StatusInvalidCommand) {
			t.Errorf("StepColor 0/0: %v, want INVALID_COMMAND", err)
		}
	})
}

// TestHueAndSaturationCommands: the hue and saturation commands at once
// (transitions not managed), with the hue's wrap on a step, and the statuses
// of fields out of range.
func TestHueAndSaturationCommands(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 10, Direction: ccdef.DirectionLongest, TransitionTime: 50})
	if read(t, srv, ccdef.AttrCurrentHue) != 10 {
		t.Error("MoveToHue unmanaged does not apply at once")
	}
	invoke(t, srv, ccdef.CmdStepHue, ccdef.StepHueRequest{StepMode: ccdef.StepModeDown, StepSize: 20, TransitionTime: 5})
	// addValueWithOverflow wraps 10 less 20 to 245 on the 0..254 wheel.
	if h := read(t, srv, ccdef.AttrCurrentHue); h != 245 {
		t.Errorf("StepHue down 20 from 10 = %d, want 245 (addValueWithOverflow)", h)
	}
	invoke(t, srv, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 100})
	invoke(t, srv, ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: ccdef.StepModeUp, StepSize: 200})
	if s := read(t, srv, ccdef.AttrCurrentSaturation); s != 254 {
		t.Errorf("StepSaturation beyond the bound = %d, want 254", s)
	}
	invoke(t, srv, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 77, Saturation: 33})
	if read(t, srv, ccdef.AttrCurrentHue) != 77 || read(t, srv, ccdef.AttrCurrentSaturation) != 33 {
		t.Error("MoveToHueAndSaturation")
	}
	// Move and the unmanaged engine: MoveHue has no end value, so the hue
	// is left alone; MoveSaturation moves to the bound in its direction,
	// which an unmanaged light takes at once (ColorControlServer.ts
	// :714-722 at 2fc8945be).
	invoke(t, srv, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp, Rate: 10})
	invoke(t, srv, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: ccdef.MoveModeDown, Rate: 10})
	if read(t, srv, ccdef.AttrCurrentHue) != 77 || read(t, srv, ccdef.AttrCurrentSaturation) != 0 {
		t.Errorf("unmanaged Moves: hue %d saturation %d, want 77 and the bound 0", read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation))
	}
	for name, tc := range map[string]struct {
		cmd    datatype.CommandID
		fields any
		want   contract.Status
	}{
		"MoveHue rate 0":           {ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: ccdef.MoveModeUp}, contract.StatusInvalidCommand},
		"MoveSaturation rate 0":    {ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: ccdef.MoveModeDown}, contract.StatusInvalidCommand},
		"StepHue size 0":           {ccdef.CmdStepHue, ccdef.StepHueRequest{StepMode: ccdef.StepModeUp}, contract.StatusInvalidCommand},
		"StepSaturation size 0":    {ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: ccdef.StepModeUp}, contract.StatusInvalidCommand},
		"EnhancedStepHue size 0":   {ccdef.CmdEnhancedStepHue, ccdef.EnhancedStepHueRequest{StepMode: ccdef.StepModeUp}, contract.StatusInvalidCommand},
		"EnhancedMoveHue rate 0":   {ccdef.CmdEnhancedMoveHue, ccdef.EnhancedMoveHueRequest{MoveMode: ccdef.MoveModeUp}, contract.StatusInvalidCommand},
		"MoveToHue hue 255":        {ccdef.CmdMoveToHue, map[uint8]any{0: uint64(255), 1: uint64(0), 2: uint64(0), 3: uint64(0), 4: uint64(0)}, contract.StatusConstraintError},
		"MoveToHue direction 4":    {ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Direction: 4}, contract.StatusConstraintError},
		"MoveHue mode 2":           {ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: 2, Rate: 1}, contract.StatusConstraintError},
		"StepSaturation mode 0":    {ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: 0, StepSize: 1}, contract.StatusConstraintError},
		"MoveToSaturation 255":     {ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 255}, contract.StatusConstraintError},
		"MoveToColor x 65280":      {ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 65280}, contract.StatusConstraintError},
		"MoveToColor tt 65535":     {ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{TransitionTime: 65535}, contract.StatusConstraintError},
		"ColorLoopSet action 3":    {ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{Action: 3}, contract.StatusConstraintError},
		"ColorLoopSet direction 2": {ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{Direction: 2}, contract.StatusConstraintError},
		"MoveToHue no fields":      {ccdef.CmdMoveToHue, nil, contract.StatusInvalidCommand},
	} {
		_, err := invokeWire(context.Background(), srv, tc.cmd, tc.fields)
		if !statusIs(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// TestEnhancedHueCommands: the enhanced commands switch EnhancedColorMode
// to the enhanced hue and ColorMode to hue and saturation; a plain hue
// command afterwards sets both to hue and saturation, as matter.js's
// #setHueColorMode (ColorControlServer.ts:1223-1229 at 2fc8945be).
func TestEnhancedHueCommands(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 40000, Direction: ccdef.DirectionUp})
	if read(t, srv, ccdef.AttrEnhancedCurrentHue) != 40000 || read(t, srv, ccdef.AttrEnhancedColorMode) != 3 || read(t, srv, ccdef.AttrColorMode) != 0 {
		t.Error("EnhancedMoveToHue")
	}
	invoke(t, srv, ccdef.CmdEnhancedStepHue, ccdef.EnhancedStepHueRequest{StepMode: ccdef.StepModeUp, StepSize: 30000})
	// addValueWithOverflow wraps 40000 plus 30000 to 4464 on the 0..65535 wheel.
	if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h != 4464 {
		t.Errorf("EnhancedStepHue wrap = %d, want 4464", h)
	}
	invoke(t, srv, ccdef.CmdEnhancedMoveToHueAndSaturation, ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 1234, Saturation: 200})
	if read(t, srv, ccdef.AttrEnhancedCurrentHue) != 1234 || read(t, srv, ccdef.AttrCurrentSaturation) != 200 {
		t.Error("EnhancedMoveToHueAndSaturation")
	}
	// A hue command takes the plain hue and saturation mode, the hue the
	// enhanced hue's upper 8 bits first (#setHueColorMode(false),
	// setEnhancedColorMode, ColorControlServer.ts:1223-1229, :1535 at
	// 2fc8945be).
	invoke(t, srv, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 5})
	if read(t, srv, ccdef.AttrEnhancedColorMode) != 0 || read(t, srv, ccdef.AttrCurrentHue) != 5 {
		t.Error("MoveToHue left the enhanced mode")
	}
	// The enhanced mode again derives the enhanced hue from the hue
	// (#deriveEnhancedHue, ColorControlServer.ts:1942-1946): StepHue by 1
	// from 5 << 8.
	invoke(t, srv, ccdef.CmdEnhancedStepHue, ccdef.EnhancedStepHueRequest{StepMode: ccdef.StepModeUp, StepSize: 1})
	if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h != 5<<8+1 {
		t.Errorf("EnhancedStepHue after the switch = %d, want %d", h, 5<<8+1)
	}
}

// TestColorLoopSet: activating keeps the current enhanced hue and starts
// from the start hue; a changed time leaves the loop active; deactivating
// restores the kept hue.
func TestColorLoopSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, allColorFeatures, true)
		invoke(t, srv, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 5000})
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
			UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateDirection | ccdef.UpdateFlagsUpdateTime | ccdef.UpdateFlagsUpdateStartHue,
			Action:      ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue,
			Direction:   ccdef.ColorLoopDirectionDecrement, Time: 10, StartHue: 30000,
		})
		if read(t, srv, ccdef.AttrColorLoopActive) != 1 || read(t, srv, ccdef.AttrColorLoopStoredEnhancedHue) != 5000 ||
			read(t, srv, ccdef.AttrColorLoopStartEnhancedHue) != 30000 || read(t, srv, ccdef.AttrColorLoopTime) != 10 ||
			read(t, srv, ccdef.AttrColorLoopDirection) != 0 {
			t.Fatal("ColorLoopSet did not take its fields")
		}
		time.Sleep(time.Second)
		// One turn per 10 s, downwards from 30000: floor(65535/10) a second;
		// the step at 1 s may not have run yet (0.9 s: 30000-5898).
		if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h > 30000-5800 || h < 30000-6600 {
			t.Errorf("after 1 s the loop is at %d, want about %d", h, 30000-6553)
		}
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateTime, Time: 20})
		if read(t, srv, ccdef.AttrColorLoopTime) != 20 || read(t, srv, ccdef.AttrColorLoopActive) != 1 {
			t.Error("a changed loop time did not keep the loop running")
		}
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: ccdef.ColorLoopActionDeactivate})
		if read(t, srv, ccdef.AttrColorLoopActive) != 0 || read(t, srv, ccdef.AttrEnhancedCurrentHue) != 5000 {
			t.Error("deactivating did not restore the kept enhanced hue")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if read(t, srv, ccdef.AttrEnhancedCurrentHue) != 5000 {
			t.Error("the hue moved after the loop stopped")
		}
	})
}

// TestColorLoopTimeZeroTurnsOnceASecond: a loop started with ColorLoopTime
// 0 moves the hue, one turn a second, as connectedhomeip takes a zero time
// for one second (loopTimeSec, ColorControlCluster.cpp:913 at 043d5633,
// BD-chip-ColorControl-LoopTimeZero); the attribute keeps
// reading 0. matter.js divides by `colorLoopTime`
// (ColorControlServer.ts:1301 at 2fc8945be), with ColorLoopActive set
// Active before it (:1186), over a hue that does not move — the
// divergence this test pins.
func TestColorLoopTimeZeroTurnsOnceASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := colorLight(t, allColorFeatures, true)
		invoke(t, srv, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{
			UpdateFlags: ccdef.UpdateFlagsUpdateAction | ccdef.UpdateFlagsUpdateDirection | ccdef.UpdateFlagsUpdateTime | ccdef.UpdateFlagsUpdateStartHue,
			Action:      ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue,
			Direction:   ccdef.ColorLoopDirectionIncrement, Time: 0, StartHue: 1000,
		})
		if read(t, srv, ccdef.AttrColorLoopActive) != 1 || read(t, srv, ccdef.AttrColorLoopTime) != 0 {
			t.Fatal("ColorLoopSet with Time 0 did not start the loop with ColorLoopTime 0")
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		// About half a turn in half a second (the first step counts one
		// step interval more, as every transition's): floor(65535/1) a
		// second.
		if h := read(t, srv, ccdef.AttrEnhancedCurrentHue); h < 1000+30000 || h > 1000+42000 {
			t.Errorf("after 0.5 s the loop is at %d, want about half a turn past 1000", h)
		}
	})
}

// TestColorModeSwitchConverts: a command of another mode converts the
// current colour into the new mode's attributes by matter.js's conversions
// (switchColorMode), without a write of its own.
func TestColorModeSwitchConverts(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	sink := &colorSink{}
	srv.SetColorWriter(sink)
	// CT → XY: 250 mireds is 4000 K, the table's x/y.
	invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 250})
	invoke(t, srv, ccdef.CmdStepColor, ccdef.StepColorRequest{StepX: 1})
	wx, wy, _ := ccdef.MiredsToXY(250)
	if x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY); x != uint64(jsRound(wx*65536))+1 || y != uint64(jsRound(wy*65536)) {
		t.Errorf("CT 250 → XY gives %d/%d, want %v/%v (+1 step)", x, y, jsRound(wx*65536), jsRound(wy*65536))
	}
	// XY → CT: McCamy, cropped to 153..370.
	invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 21000, ColorY: 21500}) // x 0.32 y 0.33
	invoke(t, srv, ccdef.CmdStepColorTemperature, ccdef.StepColorTemperatureRequest{StepMode: ccdef.StepModeUp, StepSize: 1})
	want := min(max(ccdef.XYToMireds(21000.0/65536, 21500.0/65536), 153), 370) + 1
	if m := read(t, srv, ccdef.AttrColorTemperatureMireds); float64(m) != want {
		t.Errorf("XY → CT gives %d, want %v", m, want)
	}
	// CT → HS through x/y; StepSaturation by 1 switches the mode (a Stop
	// does not: moveSaturation, ColorControlServer.ts:692-703 at 2fc8945be).
	h, s, ok := ccdef.MiredsToHSV(float64(read(t, srv, ccdef.AttrColorTemperatureMireds)))
	invoke(t, srv, ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: ccdef.StepModeUp, StepSize: 1})
	if !ok || read(t, srv, ccdef.AttrCurrentHue) != uint64(jsRound(h*254/360)) || read(t, srv, ccdef.AttrCurrentSaturation) != uint64(jsRound(s*254))+1 {
		t.Errorf("CT → HS gives hue %d sat %d, want %v %v (+1 step)", read(t, srv, ccdef.AttrCurrentHue), read(t, srv, ccdef.AttrCurrentSaturation), h, s)
	}
	// HS → XY.
	invoke(t, srv, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 85, Saturation: 254})
	writes := len(sink.colors)
	invoke(t, srv, ccdef.CmdStepColor, ccdef.StepColorRequest{StepY: 1})
	hx, hy := ccdef.HSVToXY(85.0*360/254, 1)
	if read(t, srv, ccdef.AttrCurrentX) != uint64(jsRound(hx*65536)) || read(t, srv, ccdef.AttrCurrentY) != uint64(jsRound(hy*65536))+1 {
		t.Error("HS → XY")
	}
	// The switch converts the attributes without the writer: the device
	// keeps its colour (matter.js switchColorMode changes state only,
	// ColorControlServer.ts:1560-1648 at 2fc8945be; issue #79). The step
	// is the one write.
	if n := len(sink.colors) - writes; n != 1 {
		t.Errorf("the mode switch and the step wrote %d colours, want the step's 1", n)
	}
	if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeXY) {
		t.Error("the mode did not switch to XY")
	}
	// XY → HS through xyToHsv (ColorControlServer.ts:1599 at 2fc8945be).
	x, y := read(t, srv, ccdef.AttrCurrentX), read(t, srv, ccdef.AttrCurrentY)
	ch, cs := ccdef.XYToHSV(float64(x)/65536, float64(y)/65536)
	invoke(t, srv, ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: ccdef.StepModeDown, StepSize: 1})
	if read(t, srv, ccdef.AttrCurrentHue) != uint64(jsRound(ch*254/360)) || read(t, srv, ccdef.AttrCurrentSaturation) != max(uint64(jsRound(cs*254)), 1)-1 {
		t.Error("XY → HS does not convert with xyToHsv")
	}
}

// TestColorWriterRefusal: a ColorWriter error fails the command and keeps
// CurrentX and the colour mode.
func TestColorWriterRefusal(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	srv.SetColorWriter(&colorSink{err: errors.New("bulb gone")})
	if _, err := invokeWire(context.Background(), srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 100, ColorY: 100}); err == nil {
		t.Fatal("a refused colour succeeded")
	}
	if read(t, srv, ccdef.AttrColorMode) != uint64(light.ColorModeHueSaturation) || read(t, srv, ccdef.AttrCurrentX) != 24939 {
		t.Error("a refused colour changed the state")
	}
	srv.SetColorWriter(nil)
	invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 100, ColorY: 100})
	if got := srv.Color(); got.X != 100 || got.Y != 100 || got.Mode != light.ColorModeXY {
		t.Errorf("Color() = %+v", got)
	}
}

// TestNewCommandsExecuteIfOff: the "move to" commands of hue, saturation and
// x/y, StepColor and ColorLoopSet run the ExecuteIfOff gate: off without the
// option they change nothing; the override runs MoveToColor.
func TestNewCommandsExecuteIfOff(t *testing.T) {
	t.Parallel()
	o := &onOff{}
	srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures, OnOff: o}))
	before := srv.Color()
	for cmd, fields := range map[datatype.CommandID]any{
		ccdef.CmdMoveToHue:                      ccdef.MoveToHueRequest{Hue: 9},
		ccdef.CmdMoveToSaturation:               ccdef.MoveToSaturationRequest{Saturation: 9},
		ccdef.CmdMoveToHueAndSaturation:         ccdef.MoveToHueAndSaturationRequest{Hue: 9, Saturation: 9},
		ccdef.CmdMoveToColor:                    ccdef.MoveToColorRequest{ColorX: 9, ColorY: 9},
		ccdef.CmdStepColor:                      ccdef.StepColorRequest{StepX: 9},
		ccdef.CmdEnhancedMoveToHue:              ccdef.EnhancedMoveToHueRequest{EnhancedHue: 9},
		ccdef.CmdEnhancedMoveToHueAndSaturation: ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 9, Saturation: 9},
		ccdef.CmdColorLoopSet:                   ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: 2},
	} {
		invoke(t, srv, cmd, fields)
		if srv.Color() != before {
			t.Errorf("command 0x%02X ran while off", cmd)
		}
	}
	invoke(t, srv, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 9, ColorY: 9, OptionsMask: 1, OptionsOverride: 1})
	if c := srv.Color(); c.X != 9 || c.Y != 9 {
		t.Error("the ExecuteIfOff override did not run the command")
	}
}

// TestSyncColorTemperatureOnlyInCTMode: matter.js
// syncColorTemperatureWithLevel couples only in the colour temperature
// mode.
func TestSyncColorTemperatureOnlyInCTMode(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	if err := srv.SyncColorTemperatureWithLevel(context.Background(), 254); err != nil {
		t.Fatal(err)
	}
	if read(t, srv, ccdef.AttrColorTemperatureMireds) != 250 {
		t.Error("the level coupled the colour temperature in the hue and saturation mode")
	}
	invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300})
	_ = srv.SyncColorTemperatureWithLevel(context.Background(), 254)
	if read(t, srv, ccdef.AttrColorTemperatureMireds) != 153 {
		t.Error("the level did not couple in the colour temperature mode")
	}
}

// TestSceneRecall: MatterApplySceneValues recalls each mode's values,
// switches to the scene's mode and restarts a colour loop
// (ColorControlServer.ts #applySceneValues :1973-2012 at 2fc8945be); a
// hue and saturation scene moves the saturation alone, and a scene
// without a mode is in the hue and saturation mode, which a CT-only light
// does not support.
func TestSceneRecall(t *testing.T) {
	t.Parallel()
	srv := colorLight(t, allColorFeatures, false)
	ctx := context.Background()
	srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 1, ccdef.AttrCurrentX: 16000, ccdef.AttrCurrentY: 13000}, 0)
	if c := srv.Color(); c.Mode != light.ColorModeXY || c.X != 16000 || c.Y != 13000 {
		t.Errorf("XY scene: %+v", c)
	}
	srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 2, ccdef.AttrColorTemperatureMireds: 250}, 0)
	if c := srv.Color(); c.Mode != light.ColorModeColorTemperature || c.ColorTemperatureMireds != 250 {
		t.Errorf("CT scene: %+v", c)
	}
	srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 3, ccdef.AttrEnhancedCurrentHue: 12000, ccdef.AttrCurrentSaturation: 70}, 0)
	if c := srv.Color(); c.Mode != light.ColorModeEnhancedHueSaturation || c.EnhancedHue != 12000 || c.Saturation != 70 {
		t.Errorf("enhanced hue scene: %+v", c)
	}
	// The enhanced to the plain hue mode sets the hue from the enhanced
	// hue's upper 8 bits (12000 >> 8 = 46); the scene's enhanced hue is
	// not recalled.
	srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrEnhancedColorMode: 0, ccdef.AttrEnhancedCurrentHue: 0xC800, ccdef.AttrCurrentSaturation: 50}, 0)
	if c := srv.Color(); c.Mode != light.ColorModeHueSaturation || c.Hue != 12000>>8 || c.Saturation != 50 {
		t.Errorf("hue and saturation scene: %+v", c)
	}
	srv.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrColorLoopActive: 1, ccdef.AttrColorLoopDirection: 1, ccdef.AttrColorLoopTime: 5}, 0)
	if read(t, srv, ccdef.AttrColorLoopActive) != 1 || read(t, srv, ccdef.AttrColorLoopTime) != 5 || read(t, srv, ccdef.AttrEnhancedColorMode) != 3 {
		t.Error("loop scene did not start the colour loop")
	}
	ct := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	before := read(t, ct, ccdef.AttrColorTemperatureMireds)
	ct.MatterApplySceneValues(ctx, map[datatype.AttributeID]uint64{ccdef.AttrColorTemperatureMireds: before + 10}, 0)
	if read(t, ct, ccdef.AttrColorTemperatureMireds) != before {
		t.Error("a CT-only light recalled a scene stored without its mode")
	}
}

func jsRound(v float64) float64 {
	if v < 0 {
		return -jsRound(-v)
	}
	return float64(int64(v + 0.5))
}

// TestXYToHueSaturationConvertsTheColour pins the XY → hue and saturation
// switch on one known colour: the x/y of full green (hue 120°, saturation
// 1) switches back to CurrentHue 85 (120° of 254) and a saturation near
// 254 (xyToHsv, ColorControlServer.ts:1599 at 2fc8945be).
func TestXYToHueSaturationConvertsTheColour(t *testing.T) {
	t.Parallel()
	gx, gy := ccdef.HSVToXY(120, 1)
	mode := light.ColorModeXY
	srv := mustServer(light.New(light.Config{
		Version:  versiontest.Profile(),
		Features: allColorFeatures, InitialColorMode: &mode,
		InitialX: uint16(jsRound(gx * 65536)), InitialY: uint16(jsRound(gy * 65536)),
	}))
	invoke(t, srv, ccdef.CmdStepHue, ccdef.StepHueRequest{StepMode: ccdef.StepModeUp, StepSize: 1})
	if h := read(t, srv, ccdef.AttrCurrentHue) - 1; h < 84 || h > 86 {
		t.Errorf("green x/y switched to CurrentHue %d, want 85", h)
	}
	if s := read(t, srv, ccdef.AttrCurrentSaturation); s < 245 {
		t.Errorf("green x/y switched to CurrentSaturation %d, want about 254", s)
	}
}

// TestRemainingTimeReportsAtCommandTime is steps 36-39 of
// connectedhomeip's TC-CC-2.2 on the server: MoveToColorTemperature over
// 10 s, 5 s later another over 15 s. RemainingTime is reported three times —
// 100 and 150 at the instant of each command, with that value, and 0 at the
// end — as matter.js Transitions.start / #updateRemainingTime emit it (a
// command's remaining time of at least a second that differs by more than a
// second from the last reported one, and after a reported 0 one of more than
// a second). Neither the transition's 100 ms steps nor the colour
// temperature's quieter reports move or add a RemainingTime report.
func TestRemainingTimeReportsAtCommandTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mode := light.ColorModeColorTemperature
		srv := mustServer(light.New(light.Config{
			Version:  versiontest.Profile(),
			Features: allColorFeatures, MinMireds: 153, MaxMireds: 500, InitialMireds: 153,
			InitialColorMode: &mode, ManageTransitions: true,
		}))
		r := watch(srv, ccdef.AttrRemainingTime)
		invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 250, TransitionTime: 100})
		time.Sleep(5 * time.Second)
		invoke(t, srv, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 500, TransitionTime: 150})
		time.Sleep(20 * time.Second)
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		want := []report{
			{ccdef.AttrRemainingTime, 100, 0},
			{ccdef.AttrRemainingTime, 150, 5 * time.Second},
			{ccdef.AttrRemainingTime, 0, 0}, // time checked below
		}
		if len(r.entries) != len(want) {
			t.Fatalf("RemainingTime reports %+v, want three", r.entries)
		}
		for i := range 2 {
			if r.entries[i] != want[i] {
				t.Errorf("report %d = %+v, want %+v", i, r.entries[i], want[i])
			}
		}
		if e := r.entries[2]; e.value != 0 || e.at < 19*time.Second || e.at > 20*time.Second {
			t.Errorf("last report %+v, want 0 about 15 s after the second command", e)
		}
	})
}
