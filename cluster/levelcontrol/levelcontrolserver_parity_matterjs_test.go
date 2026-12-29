// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/level-control/LevelControlServerTest.ts
// at 2fc8945be: the transition timers stopping when the node closes, a
// LevelControl server of an anonymous class with downlevel features. The
// other cases are ported in cluster/transition
// (TestStepCadenceRoundingAndFinish,
// TestRemainingTimeReportsOnCommandChanges) and in this package
// (TestExecuteIfOff, TestStepMoveAndStartup and the
// TestParityMatterJS_LevelControl… tests). The case matter.js keeps
// commented out as non-deterministic ("emits CurrentLevel and
// RemainingTime updates quietly", LevelControlServerTest.ts:33-62) is not
// ported: its vector puts the first CurrentLevel report 300 ms after the
// RemainingTime report, the Go server reports it at the first step
// (100 ms), so every later level of the vector is sampled at another phase
// of the quiet interval.
//
// The cases run on a MockServerNode in matter.js; the port runs them on a
// fabrictest device (parity_matterjs_helpers_test.go). node.close is the
// device's Stop, which quiesces every cluster server (bridge Stop,
// contract.Lifecycle). MockTime.timerCountFor counts the timers of
// one name; the port gives the LevelControl server a fake clock of its own
// and counts that clock's armed timers — the transition's step timer and
// the CurrentLevel quieter's deferred report, matter.js's
// "transition-…-LevelControlBaseServer" and "delayed emit".
package levelcontrol_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
)

// changeLevelRequest is changeLevel's MoveToLevel (LevelControlServerTest.ts:1076-1094).
var changeLevelRequest = lvldef.MoveToLevelRequest{Level: 254, TransitionTime: nullable(u16(150))}

func TestParityMatterJS_LevelControlServerTest(t *testing.T) {
	t.Run("stops transition timers when destroyed", testStopsTimersWhenDestroyed)
	t.Run("works with anonymous class and downlevel features", testAnonymousClass)
}

// testStopsTimersWhenDestroyed is LevelControlServerTest.ts:306-335.
func testStopsTimersWhenDestroyed(t *testing.T) {
	clk := clocktest.New(fabrictest.DefaultStart)
	// No timers initially.
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers before the node starts", n)
	}
	l := newNodeLight(t, nodeLightOptions{level: 1, on: true, clock: clk})
	// Partial steps so the transition does not complete: 50 steps leave a
	// deferred CurrentLevel report queued.
	l.invoke(t, lvldef.CmdMoveToLevel, changeLevelRequest)
	for range 50 {
		clk.Advance(99 * time.Millisecond)
	}
	// The transition timer and the deferred emit timer (expectTimers(1),
	// LevelControlServerTest.ts:352-357, for each name).
	if armed := clk.Armed(); len(armed) != 2 {
		t.Fatalf("armed timers %v, want the transition's and the deferred report's", armed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := l.dev.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if armed := clk.Armed(); len(armed) != 0 {
		t.Fatalf("armed timers %v after the node closed, want none", armed)
	}
	// Beyond when a timer would have fired: nothing runs.
	level, _ := l.lamp.state()
	clk.Advance(100 * time.Second)
	if after, _ := l.lamp.state(); after != level {
		t.Fatalf("the level moved from %d to %d after the node closed", level, after)
	}
}

// testAnonymousClass is "works with anonymous class and downlevel
// features", LevelControlServerTest.ts:337-349: a DimmableLight whose
// LevelControl server is an anonymous subclass with the Lighting feature
// alone. The Go form of an anonymous subclass is an unnamed struct type
// embedding the server; the port selects OnOff (OO) beside Lighting — that
// the node starts is what the case checks.
func testAnonymousClass(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{})
	d := newDevice(1, true)
	srv := struct{ *levelcontrol.Server }{mustServer(levelcontrol.New(levelcontrol.PortConfig{
		Version: versiontest.Profile(),
		Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, Transitions: &levelcontrol.Transitions{OnOff: d, Clock: site.Clock()},
	}))}
	dev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{
		fabrictest.Endpoint("light:1", datatype.DeviceTypeID(deviceTypeDimmableLight), []contract.ClusterServer{srv}...),
	}})
	if _, ok := dev.EndpointOf("light:1"); !ok {
		t.Fatal("the light has no endpoint")
	}
}
