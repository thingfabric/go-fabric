// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light_test

import (
	"context"
	"maps"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/light"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestColorControlFieldShapes: every command takes its fields as the
// generated request (value or pointer) alone; any other shape is
// INVALID_COMMAND. The tag map of a case is the wire payload, decoded
// through the definition as the bridge decodes it ([invokeWire]), with the
// statuses it answers: every field is mandatory, so an absent one is
// INVALID_COMMAND, a value that is not an integer of the field's
// signedness is INVALID_COMMAND, and one wider than the field is
// CONSTRAINT_ERROR. The table is the guard over every decoder: each tag of
// each command's payload is dropped in turn.
func TestColorControlFieldShapes(t *testing.T) {
	t.Parallel()
	u := func(v uint64) uint64 { return v }
	cases := []struct {
		cmd    datatype.CommandID
		typed  any
		ptr    any
		tagMap map[uint8]any
	}{
		{
			ccdef.CmdMoveToHue,
			ccdef.MoveToHueRequest{Hue: 5},
			&ccdef.MoveToHueRequest{Hue: 5},
			map[uint8]any{0: u(5), 1: u(0), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveHue,
			ccdef.MoveHueRequest{MoveMode: 1, Rate: 1},
			&ccdef.MoveHueRequest{MoveMode: 3, Rate: 1},
			map[uint8]any{0: u(0), 1: u(0), 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdStepHue,
			ccdef.StepHueRequest{StepMode: 1, StepSize: 1},
			&ccdef.StepHueRequest{StepMode: 3, StepSize: 1},
			map[uint8]any{0: u(1), 1: u(1), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveToSaturation,
			ccdef.MoveToSaturationRequest{Saturation: 3},
			&ccdef.MoveToSaturationRequest{},
			map[uint8]any{0: u(3), 1: u(0), 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdMoveSaturation,
			ccdef.MoveSaturationRequest{MoveMode: 1, Rate: 1},
			&ccdef.MoveSaturationRequest{},
			map[uint8]any{0: u(3), 1: u(5), 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdStepSaturation,
			ccdef.StepSaturationRequest{StepMode: 1, StepSize: 1},
			&ccdef.StepSaturationRequest{StepMode: 3, StepSize: 1},
			map[uint8]any{0: u(1), 1: u(1), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveToHueAndSaturation,
			ccdef.MoveToHueAndSaturationRequest{Hue: 1},
			&ccdef.MoveToHueAndSaturationRequest{},
			map[uint8]any{0: u(2), 1: u(2), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveToColor,
			ccdef.MoveToColorRequest{ColorX: 1},
			&ccdef.MoveToColorRequest{},
			map[uint8]any{0: u(2), 1: u(2), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveColor,
			ccdef.MoveColorRequest{RateX: -1},
			&ccdef.MoveColorRequest{},
			map[uint8]any{0: int64(-5), 1: 3, 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdStepColor,
			ccdef.StepColorRequest{StepY: -1},
			&ccdef.StepColorRequest{StepX: 1},
			map[uint8]any{0: int16(4), 1: int8(-2), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdMoveToColorTemperature,
			ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 200},
			&ccdef.MoveToColorTemperatureRequest{},
			map[uint8]any{0: u(300), 1: u(0), 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdEnhancedMoveToHue,
			ccdef.EnhancedMoveToHueRequest{EnhancedHue: 7},
			&ccdef.EnhancedMoveToHueRequest{},
			map[uint8]any{0: u(8), 1: u(1), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdEnhancedMoveHue,
			ccdef.EnhancedMoveHueRequest{MoveMode: 0},
			&ccdef.EnhancedMoveHueRequest{MoveMode: 1, Rate: 9},
			map[uint8]any{0: u(0), 1: u(0), 2: u(0), 3: u(0)},
		},
		{
			ccdef.CmdEnhancedStepHue,
			ccdef.EnhancedStepHueRequest{StepMode: 1, StepSize: 9},
			&ccdef.EnhancedStepHueRequest{StepMode: 3, StepSize: 9},
			map[uint8]any{0: u(1), 1: u(9), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdEnhancedMoveToHueAndSaturation,
			ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 9},
			&ccdef.EnhancedMoveToHueAndSaturationRequest{},
			map[uint8]any{0: u(9), 1: u(9), 2: u(0), 3: u(0), 4: u(0)},
		},
		{
			ccdef.CmdColorLoopSet,
			ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateStartHue, StartHue: 5},
			&ccdef.ColorLoopSetRequest{},
			map[uint8]any{0: u(4), 1: u(0), 2: u(1), 3: u(30), 4: u(0), 5: u(0), 6: u(0)},
		},
		{ccdef.CmdStopMoveStep, ccdef.StopMoveStepRequest{}, &ccdef.StopMoveStepRequest{}, map[uint8]any{0: u(0), 1: u(0)}},
		{
			ccdef.CmdMoveColorTemperature,
			ccdef.MoveColorTemperatureRequest{MoveMode: 1, Rate: 5},
			&ccdef.MoveColorTemperatureRequest{},
			map[uint8]any{0: u(0), 1: u(0), 2: u(0), 3: u(0), 4: u(0), 5: u(0)},
		},
		{
			ccdef.CmdStepColorTemperature,
			ccdef.StepColorTemperatureRequest{StepMode: 1, StepSize: 5},
			&ccdef.StepColorTemperatureRequest{StepMode: 3, StepSize: 5},
			map[uint8]any{0: u(1), 1: u(5), 2: u(0), 3: u(0), 4: u(0), 5: u(0), 6: u(0)},
		},
	}
	srv := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures}))
	for _, tc := range cases {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, tc.tagMap); !statusIs(err, contract.StatusInvalidCommand) {
			t.Errorf("command 0x%02X with a tag map handed over: %v, want INVALID_COMMAND", tc.cmd, err)
		}
		for _, fields := range []any{tc.typed, tc.ptr, tc.tagMap} {
			if _, err := invokeWire(context.Background(), srv, tc.cmd, fields); err != nil {
				t.Errorf("command 0x%02X with %T: %v", tc.cmd, fields, err)
			}
		}
		if _, err := invokeWire(context.Background(), srv, tc.cmd, "fields"); !statusIs(err, contract.StatusInvalidCommand) {
			t.Errorf("command 0x%02X with a string: %v, want INVALID_COMMAND", tc.cmd, err)
		}
		for tag := range tc.tagMap {
			m := maps.Clone(tc.tagMap)
			delete(m, tag)
			if _, err := invokeWire(context.Background(), srv, tc.cmd, m); !statusIs(err, contract.StatusInvalidCommand) {
				t.Errorf("command 0x%02X without tag %d: %v, want INVALID_COMMAND", tc.cmd, tag, err)
			}
			m = maps.Clone(tc.tagMap)
			m[tag] = "x"
			if _, err := invokeWire(context.Background(), srv, tc.cmd, m); !statusIs(err, contract.StatusInvalidCommand) {
				t.Errorf("command 0x%02X with a string at tag %d: %v, want INVALID_COMMAND", tc.cmd, tag, err)
			}
		}
	}
	before := srv.Color()
	for _, tc := range []struct {
		name   string
		cmd    datatype.CommandID
		fields map[uint8]any
		want   contract.Status
	}{
		{"ColorX wider than uint16", ccdef.CmdMoveToColor, map[uint8]any{0: uint64(1 << 20), 1: uint64(0), 2: uint64(0), 3: uint64(0), 4: uint64(0)}, contract.StatusConstraintError},
		{"ColorY negative", ccdef.CmdMoveToColor, map[uint8]any{0: uint64(0), 1: int64(-1), 2: uint64(0), 3: uint64(0), 4: uint64(0)}, contract.StatusInvalidCommand},
		{"RateX beyond int16", ccdef.CmdMoveColor, map[uint8]any{0: int64(-40000), 1: int64(0), 2: uint64(0), 3: uint64(0)}, contract.StatusConstraintError},
		{"RateY beyond int16", ccdef.CmdMoveColor, map[uint8]any{0: int64(0), 1: int64(40000), 2: uint64(0), 3: uint64(0)}, contract.StatusConstraintError},
	} {
		if _, err := invokeWire(context.Background(), srv, tc.cmd, tc.fields); !statusIs(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if c := srv.Color(); c != before {
		t.Errorf("a refused tag map moved the colour: %+v → %+v", before, c)
	}
}

// TestColorControlStopMoveStepWithoutFields: StopMoveStep without a
// payload uses no options.
func TestColorControlStopMoveStepWithoutFields(t *testing.T) {
	t.Parallel()
	srv := mustServer(light.New(light.DefaultConfig(versiontest.Profile())))
	if _, err := invokeWire(context.Background(), srv, ccdef.CmdStopMoveStep, nil); err != nil {
		t.Fatal(err)
	}
}

// TestColorControlRefusedModeSwitch: a mode switch converts the attributes
// without the ColorWriter (issue #79); a command whose own movement the
// writer then refuses fails and rolls the switch back, so the state keeps
// its mode. A movement without an end value (MoveHue, EnhancedMoveHue)
// writes nothing on a light without managed transitions, so such a command
// succeeds and the mode switches; MoveSaturation and MoveColor move to
// their bound, which such a light takes at once (ColorControlServer.ts
// :714-722, :909-918 at 2fc8945be).
func TestColorControlRefusedModeSwitch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		start    ccdef.EnhancedColorModeEnum
		cmd      datatype.CommandID
		req      any
		switches bool
	}{
		{light.ColorModeXY, ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Hue: 1}, false},
		{light.ColorModeXY, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: 1, Rate: 1}, true},
		{light.ColorModeXY, ccdef.CmdStepHue, ccdef.StepHueRequest{StepMode: 1, StepSize: 1}, false},
		{light.ColorModeXY, ccdef.CmdMoveToSaturation, ccdef.MoveToSaturationRequest{Saturation: 1}, false},
		{light.ColorModeXY, ccdef.CmdMoveSaturation, ccdef.MoveSaturationRequest{MoveMode: 1, Rate: 1}, false},
		{light.ColorModeXY, ccdef.CmdStepSaturation, ccdef.StepSaturationRequest{StepMode: 1, StepSize: 1}, false},
		{light.ColorModeXY, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 1}, false},
		{light.ColorModeXY, ccdef.CmdEnhancedMoveToHue, ccdef.EnhancedMoveToHueRequest{EnhancedHue: 1}, false},
		{light.ColorModeXY, ccdef.CmdEnhancedMoveHue, ccdef.EnhancedMoveHueRequest{MoveMode: 1, Rate: 1}, true},
		{light.ColorModeXY, ccdef.CmdEnhancedStepHue, ccdef.EnhancedStepHueRequest{StepMode: 1, StepSize: 1}, false},
		{light.ColorModeXY, ccdef.CmdEnhancedMoveToHueAndSaturation, ccdef.EnhancedMoveToHueAndSaturationRequest{EnhancedHue: 1}, false},
		{light.ColorModeXY, ccdef.CmdColorLoopSet, ccdef.ColorLoopSetRequest{UpdateFlags: ccdef.UpdateFlagsUpdateAction, Action: 1}, false},
		{light.ColorModeXY, ccdef.CmdMoveToColorTemperature, ccdef.MoveToColorTemperatureRequest{ColorTemperatureMireds: 300}, false},
		{light.ColorModeXY, ccdef.CmdMoveColorTemperature, ccdef.MoveColorTemperatureRequest{MoveMode: 1, Rate: 1}, false},
		{light.ColorModeXY, ccdef.CmdStepColorTemperature, ccdef.StepColorTemperatureRequest{StepMode: 1, StepSize: 1}, false},
		{light.ColorModeHueSaturation, ccdef.CmdMoveToColor, ccdef.MoveToColorRequest{ColorX: 1}, false},
		{light.ColorModeHueSaturation, ccdef.CmdMoveColor, ccdef.MoveColorRequest{RateX: 1}, false},
		{light.ColorModeHueSaturation, ccdef.CmdStepColor, ccdef.StepColorRequest{StepX: 1}, false},
	} {
		start := tc.start
		srv := mustServer(light.New(light.Config{
			Version:  versiontest.Profile(),
			Features: allColorFeatures, MinMireds: 153, MaxMireds: 370, InitialMireds: 250, InitialColorMode: &start,
			InitialHue: 100, InitialSaturation: 100,
		}))
		srv.SetColorWriter(&colorSink{err: context.Canceled})
		_, err := invokeWire(context.Background(), srv, tc.cmd, tc.req)
		if tc.switches {
			if err != nil {
				t.Errorf("command 0x%02X failed without a write: %v", tc.cmd, err)
			}
			if srv.Color().Mode == start {
				t.Errorf("command 0x%02X did not switch the mode", tc.cmd)
			}
			continue
		}
		if err == nil {
			t.Errorf("command 0x%02X succeeded past a refusing writer", tc.cmd)
		}
		if srv.Color().Mode != start {
			t.Errorf("command 0x%02X left mode %d, want the switch rolled back", tc.cmd, srv.Color().Mode)
		}
	}
	for _, err := range []error{
		func() error {
			_, err := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures})).
				MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.CmdMoveToHue, ccdef.MoveToHueRequest{Direction: 9})
			return err
		}(),
		func() error {
			_, err := mustServer(light.New(light.Config{Version: versiontest.Profile(), Features: allColorFeatures})).
				MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.CmdStepColor, ccdef.StepColorRequest{})
			return err
		}(),
	} {
		if err == nil || err.Error() == "" {
			t.Errorf("error %v carries no text", err)
		}
	}
}

// invokeWire invokes cmd on srv as the bridge does: a tag map stands for
// the payload a controller sends, decoded through the ColorControl
// definition first ([paritytest.WireRequest]), whose refusal answers the
// command; any other value is handed over as it is.
func invokeWire(ctx context.Context, srv interface {
	MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
}, cmd datatype.CommandID, fields any,
) (any, error) {
	if m, ok := fields.(map[uint8]any); ok {
		req, err := paritytest.WireRequest(ccdef.Definition(versiontest.Profile()), cmd, m)
		if err != nil {
			return nil, err
		}
		fields = req
	}
	return srv.MatterInvoke(ctx, cmd, fields)
}
