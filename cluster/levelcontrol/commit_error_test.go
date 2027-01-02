// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// refusingOnOff is a notifyingOnOff that refuses a switch off.
type refusingOnOff struct{ *notifyingOnOff }

var errRelay = errors.New("relay stuck")

func (o refusingOnOff) SetOnOff(ctx context.Context, on bool) error {
	if !on {
		return errRelay
	}
	return o.notifyingOnOff.SetOnOff(ctx, on)
}

// refusingCT is a colour temperature coupling that refuses to follow.
type refusingCT struct{}

var errCT = errors.New("colour temperature refused")

func (refusingCT) SyncColorTemperatureWithLevel(context.Context, uint8) error { return errCT }
func (refusingCT) ReportColorTemperatureNow()                                 {}

// TestCouplingErrorsReachTheCommand: the coupling at the commit of a
// level (matter.js #coupleOnCommit) runs inside the command, so a switch
// off the On/Off cluster refuses and a colour temperature the ColorControl
// cluster refuses fail the command that applied the level at once. The
// host has applied the level by then and keeps it; matter.js's error in
// the pre-commit rolls the level back with the transaction
// (handleError and errorRollback in #createPreCommitExecutor,
// Tx.ts:620-717); BD-Matter-LevelControl-CouplingRefusalKeepsLevel.
func TestCouplingErrorsReachTheCommand(t *testing.T) {
	t.Run("the switch off at the minimum", func(t *testing.T) {
		o := refusingOnOff{&notifyingOnOff{on: true}}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  newDevice(100, true), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o},
		}))
		err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(0))})
		if !errors.Is(err, errRelay) {
			t.Errorf("MoveToLevelWithOnOff to the minimum: %v, want the refused switch off", err)
		}
		if l := level(t, srv); l != 1 || !o.OnOff() {
			t.Errorf("level %d on %v, want 1 and still on", l, o.OnOff())
		}
	})
	t.Run("the colour temperature", func(t *testing.T) {
		o := &notifyingOnOff{on: true}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  newDevice(100, true), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o, ColorTemperature: refusingCT{}},
		}))
		couple := lvldef.OptionsBitmap(levelcontrol.OptionCoupleColorTempToLevel)
		err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
			Level: 50, TransitionTime: nullable(u16(0)), OptionsMask: couple, OptionsOverride: couple,
		})
		if !errors.Is(err, errCT) {
			t.Errorf("MoveToLevel with CoupleColorTempToLevel: %v, want the refused colour temperature", err)
		}
		if l := level(t, srv); l != 50 {
			t.Errorf("level %d, want 50", l)
		}
	})
	t.Run("the level, after the On of a source with transitions", func(t *testing.T) {
		o, d := &notifyingOnOff{}, newDevice(100, false)
		d.refuse = errRelay
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o},
		}))
		err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 50, TransitionTime: nullable(u16(0))})
		if !errors.Is(err, errRelay) || level(t, srv) != 100 || !o.OnOff() {
			t.Errorf("%v, level %d, on %t; want the source's refusal, 100 and the On standing", err, level(t, srv), o.OnOff())
		}
	})
}

// TestAnOnOverAPortLeavesOnLevelToTheHost: with the OO feature the server
// follows an On that no level command made; over a host's port the host
// applies OnLevel itself (matter.js handleOnOffChange's on branch,
// LevelControlServer.ts:786-797 at 2fc8945be, moves the held state), so
// the server moves nothing.
func TestAnOnOverAPortLeavesOnLevelToTheHost(t *testing.T) {
	o := &notifyingOnOff{}
	d := newDevice(50, false)
	d.onLevel = u8(200)
	srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
		Version: versiontest.Profile(),
		Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
		Transitions: &levelcontrol.Transitions{OnOff: o},
	}))
	_ = o.SetOnOff(context.Background(), true)
	if l := level(t, srv); l != 50 || len(d.applied) != 0 {
		t.Errorf("level %d, applied %v after an On over a port, want 50 and nothing applied", l, d.applied)
	}
}
