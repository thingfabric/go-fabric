// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/level-control/OnOffCouplingTest.ts
// at effbe2151: "keeps the commanded level when MoveToLevelWithOnOff turns
// the device on with an OnLevel" (OnOffCouplingTest.ts:36-52), under the
// subtest name "holds the on/off coupling block through a committed level
// change". The four switching cases are ported in TestOnOffCoupling and
// TestNativeSourceOnOffCoupling.
//
// matter.js applies no OnLevel to an OnOff change that a level command
// made (#reactToOnOffChange, LevelControlServer.ts:279-285), so the light
// ends at the level the command names. In Go the switch-on is the host's
// (levelcontrol.OnOff.SetOnOff; the lamp of
// parity_matterjs_helpers_test.go applies OnLevel in it) and the command's
// transition starts from there, so the level the command names is again
// the one the light ends at. "applies OnLevel to an OnOff change that
// follows a rolled back level command in the same transaction"
// (OnOffCouplingTest.ts:14-34) is not ported: a Go command commits when it
// returns and has no caller transaction to roll back.
package levelcontrol_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
)

func TestParityMatterJS_OnOffCouplingTest(t *testing.T) {
	t.Run("holds the on/off coupling block through a committed level change", func(t *testing.T) {
		// coupledLight() (OnOffCouplingTest.ts:126-137 at effbe2151): off, level 1,
		// OnLevel 100.
		l := newNodeLight(t, nodeLightOptions{level: 1, on: false, onLevel: u8(100)})
		l.invoke(t, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 50, TransitionTime: spec.NullOf[uint16]()})
		// The level is moved once: not a second time, to OnLevel.
		lv, on := l.lamp.state()
		if !on || lv != 50 {
			t.Fatalf("onOff %t, currentLevel %d; want true, 50", on, lv)
		}
		if !l.lamp.srv.OnOff() {
			t.Error("the OnOff server still reads off")
		}
	})
}
