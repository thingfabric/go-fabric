// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestNewServerCouplesToOnOffWithoutTheFeature holds [levelcontrol.New]
// with a [levelcontrol.PortConfig] to the gate [levelcontrol.New] has: a
// selection without OO still asks the endpoint's OnOff whether a plain
// command may run and couples a "with On/Off" command to it. Mirrors
// matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:833-835
// (#couplesOnOff: `withOnOff && this.agent.has(OnOffServer)`) and :861-863
// (#optionsAllowExecution) at 2fc8945be (matter.js #5123).
func TestNewServerCouplesToOnOffWithoutTheFeature(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(50, false)
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  d, Features: lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: d},
		}))
		// A plain command does not execute while the OnOff port reads off.
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 120, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 50 {
			t.Errorf("MoveToLevel without OO, OnOff port off: level %d, want 50", l)
		}
		// A "with On/Off" command switches the port on and moves the level.
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 200 {
			t.Errorf("MoveToLevelWithOnOff without OO: level %d, want 200", l)
		}
		if _, on := d.state(); !on {
			t.Error("MoveToLevelWithOnOff without OO did not switch the OnOff port on")
		}
	})
}
