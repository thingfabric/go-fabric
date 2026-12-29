// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServerMatchesTheGeneratedDefinition holds two of the selections the
// server serves, OO and OO | LT, against matter.js level-control.element.ts
// (spectest.CheckServer).
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for _, want := range []lvldef.Feature{lvldef.FeatureOnOff, lvldef.FeatureOnOff | lvldef.FeatureLighting} {
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: &fakeHost{}, Features: want}))
		spectest.CheckServer(t, srv, lvldef.Definition(versiontest.Profile()), uint32(want))
	}
}

// TestCommandsTakeTheGeneratedRequests pins that an in-process caller may
// hand over the generated request structs of all eight commands, and the
// host's port method receives them with a null carried over; the fake host
// records each as the plain request (levelcontrol.PlainOf). (The bridge fills
// in the fields a payload omits before the server sees them,
// notes/parity/by_design.md BD-Matter-LevelControl-LenientDecoders.)
func TestCommandsTakeTheGeneratedRequests(t *testing.T) {
	t.Parallel()
	tt := spec.ValueOf[uint16](20)
	rate := spec.ValueOf[uint8](5)
	null16, null8 := spec.NullOf[uint16](), spec.NullOf[uint8]()
	twenty, five := uint16(20), uint8(5)
	cases := []struct {
		cmd    datatype.CommandID
		fields any
		call   string
		want   any
	}{
		{
			lvldef.CmdMoveToLevel,
			lvldef.MoveToLevelRequest{Level: 7, TransitionTime: tt, OptionsMask: 1, OptionsOverride: 1},
			"MoveToLevel",
			lvldef.MoveToLevelRequest{Level: 7, TransitionTime: nullable(&twenty), OptionsMask: 1, OptionsOverride: 1},
		},
		{
			lvldef.CmdMoveToLevelWithOnOff,
			lvldef.MoveToLevelWithOnOffRequest{Level: 7, TransitionTime: null16},
			"MoveToLevelWithOnOff",
			lvldef.MoveToLevelRequest{Level: 7, TransitionTime: spec.NullOf[uint16]()},
		},
		{
			lvldef.CmdMove,
			lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: rate},
			"Move",
			lvldef.MoveRequest{MoveMode: lvldef.MoveModeDown, Rate: nullable(&five)},
		},
		{
			lvldef.CmdMoveWithOnOff,
			lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeUp, Rate: null8},
			"MoveWithOnOff",
			lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()},
		},
		{
			lvldef.CmdStep,
			lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 3, TransitionTime: tt},
			"Step",
			lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 3, TransitionTime: nullable(&twenty)},
		},
		{
			lvldef.CmdStepWithOnOff,
			lvldef.StepWithOnOffRequest{StepSize: 3, TransitionTime: null16, OptionsMask: 1},
			"StepWithOnOff",
			lvldef.StepRequest{StepSize: 3, OptionsMask: 1, TransitionTime: spec.NullOf[uint16]()},
		},
		{
			lvldef.CmdStop,
			lvldef.StopRequest{OptionsMask: 1, OptionsOverride: 1},
			"Stop",
			lvldef.StopRequest{OptionsMask: 1, OptionsOverride: 1},
		},
		{
			lvldef.CmdStopWithOnOff,
			lvldef.StopWithOnOffRequest{},
			"StopWithOnOff",
			lvldef.StopRequest{},
		},
	}
	for _, tc := range cases {
		host := &fakeHost{level: 50, levelKnown: true} // Move and Step need a level (#assertCurrentLevelKnown)
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: host}))
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.cmd, forCommand(tc.cmd, tc.fields)); err != nil {
			t.Fatalf("%s: %v", tc.call, err)
		}
		if len(host.calls) != 1 || host.calls[0] != tc.call {
			t.Fatalf("%s: host calls %v", tc.call, host.calls)
		}
		if !reflect.DeepEqual(host.payloads[0], tc.want) {
			t.Errorf("%s: host received %+v, want %+v", tc.call, host.payloads[0], tc.want)
		}
	}
}
