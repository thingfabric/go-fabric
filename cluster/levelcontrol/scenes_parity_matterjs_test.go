// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"errors"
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
)

// scenesPort is the endpoint's ScenesManagement as the LevelControl
// server's scenes port sees it: it counts the invalidations.
type scenesPort struct {
	mu          sync.Mutex
	invalidated int
}

func (p *scenesPort) MakeAllFabricSceneInfoEntriesInvalid() {
	p.mu.Lock()
	p.invalidated++
	p.mu.Unlock()
}
func (*scenesPort) StoreGlobalScene(context.Context, datatype.FabricIndex)  {}
func (*scenesPort) RecallGlobalScene(context.Context, datatype.FabricIndex) {}

// take returns the invalidations since the last call.
func (p *scenesPort) take() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.invalidated
	p.invalidated = 0
	return n
}

// TestCommandsInvalidateTheSceneAfterTheGate holds the engine path to
// matter.js packages/node/src/behaviors/level-control/LevelControlServer.ts
// at 2fc8945be: the plain commands invalidate the current scene only past
// the ExecuteIfOff gate (moveToLevel :299-306, move :420-425, step
// :494-499, stop :562-567), the "with On/Off" ones always (:323, :441,
// :520, :578); a command that fails changes nothing, its transaction
// rolled back (packages/protocol/src/action/server/CommandInvokeResponse.ts:515-522).
func TestCommandsInvalidateTheSceneAfterTheGate(t *testing.T) {
	d := newDevice(100, false)
	srv := engineServer(d, nil)
	if srv.MatterInvalidatesScenes() {
		t.Fatal("the server claims the invalidation without a scenes port")
	}
	port := &scenesPort{}
	srv.SetScenes(port)
	if !srv.MatterInvalidatesScenes() {
		t.Fatal("the server leaves the invalidation to the endpoint with a scenes port")
	}
	zero := u16(0)
	plain := []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(zero)}},
		{lvldef.CmdMove, lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()}},
		{lvldef.CmdStep, lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 10, TransitionTime: nullable(zero)}},
		{lvldef.CmdStop, lvldef.StopRequest{}},
	}
	for _, c := range plain {
		if err := invoke(t, srv, c.cmd, c.fields); err != nil {
			t.Fatalf("command 0x%02X: %v", c.cmd, err)
		}
		if n := port.take(); n != 0 {
			t.Errorf("command 0x%02X the gate refused invalidated the scene %d times", c.cmd, n)
		}
	}
	if l := level(t, srv); l != 100 {
		t.Fatalf("the gated commands moved the level to %d", l)
	}
	withOnOff := []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{lvldef.CmdStopWithOnOff, lvldef.StopWithOnOffRequest{}},
		{lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 150, TransitionTime: nullable(zero)}},
		{lvldef.CmdMoveWithOnOff, lvldef.MoveWithOnOffRequest{MoveMode: lvldef.MoveModeDown, Rate: spec.NullOf[uint8]()}},
		{lvldef.CmdStepWithOnOff, lvldef.StepWithOnOffRequest{StepMode: lvldef.StepModeUp, StepSize: 10, TransitionTime: nullable(zero)}},
	}
	for _, c := range withOnOff {
		if err := invoke(t, srv, c.cmd, c.fields); err != nil {
			t.Fatalf("command 0x%02X: %v", c.cmd, err)
		}
		if n := port.take(); n != 1 {
			t.Errorf("command 0x%02X invalidated the scene %d times, want 1", c.cmd, n)
		}
	}
	// On, the plain commands pass the gate.
	if err := d.SetOnOff(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	for _, c := range plain {
		if err := invoke(t, srv, c.cmd, c.fields); err != nil {
			t.Fatalf("command 0x%02X: %v", c.cmd, err)
		}
		if n := port.take(); n != 1 {
			t.Errorf("command 0x%02X on a light that is on invalidated the scene %d times, want 1", c.cmd, n)
		}
	}
	// A Step at a null level fails (FAILURE) and leaves the scene.
	d.mu.Lock()
	d.known = false
	d.mu.Unlock()
	if err := invoke(t, srv, lvldef.CmdStep, plain[2].fields); err == nil {
		t.Fatal("Step at a null level succeeded")
	}
	if n := port.take(); n != 0 {
		t.Errorf("a failed Step invalidated the scene %d times", n)
	}
}

// TestHandOffCommandsInvalidateTheScene holds the hand-off path to the same
// lines: over a NativeSource, whose gate is the module's, a plain command
// the gate refuses leaves the scene valid; over a host's port, which
// applies its gate where the server cannot see it, every command the port
// accepts ends the scene.
func TestHandOffCommandsInvalidateTheScene(t *testing.T) {
	srv, _ := nativeServer(100, false, true, levelcontrol.NativeConfig{})
	port := &scenesPort{}
	srv.SetScenes(port)
	if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(0))}); err != nil {
		t.Fatal(err)
	}
	if n := port.take(); n != 0 {
		t.Errorf("a gated MoveToLevel over a NativeSource invalidated the scene %d times", n)
	}
	if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
		Level: 200, TransitionTime: nullable(u16(0)),
		OptionsMask: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff), OptionsOverride: lvldef.OptionsBitmap(levelcontrol.OptionExecuteIfOff),
	}); err != nil {
		t.Fatal(err)
	}
	if n := port.take(); n != 1 {
		t.Errorf("MoveToLevel with ExecuteIfOff over a NativeSource invalidated the scene %d times, want 1", n)
	}

	host := mustServer(levelcontrol.New(levelcontrol.PortConfig{Version: versiontest.Profile(), Source: newDevice(100, false), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting}))
	host.SetScenes(port)
	if err := invoke(t, host, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
		t.Fatal(err)
	}
	if n := port.take(); n != 1 {
		t.Errorf("a Stop the host's port accepted invalidated the scene %d times, want 1", n)
	}
}

// TestReplacedCommandIsTheWholeCommand: a command the host replaced
// through Handle is the host's handler alone
// (specserver.CommandRegistrar): neither an accepted nor a refused one
// invalidates the scene — the server runs nothing of its own for it.
func TestReplacedCommandIsTheWholeCommand(t *testing.T) {
	srv := engineServer(newDevice(100, true), nil)
	port := &scenesPort{}
	srv.SetScenes(port)
	refusal := errors.New("not now")
	var refuse bool
	if err := srv.Handle(lvldef.CmdMoveToLevel, func(context.Context, any) (any, error) {
		if refuse {
			return nil, refusal
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 50, TransitionTime: nullable(u16(0))}); err != nil {
		t.Fatal(err)
	}
	if n := port.take(); n != 0 {
		t.Errorf("a MoveToLevel the host's handler accepted invalidated the scene %d times, want 0", n)
	}
	if l := level(t, srv); l != 100 {
		t.Errorf("the server moved the level of a replaced command to %d", l)
	}
	refuse = true
	if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 60, TransitionTime: nullable(u16(0))}); !errors.Is(err, refusal) {
		t.Fatalf("the handler's refusal: %v", err)
	}
	if n := port.take(); n != 0 {
		t.Errorf("a MoveToLevel the host's handler refused invalidated the scene %d times, want 0", n)
	}
}

// ctProbe is a ColorTemperatureCoupling that counts its calls.
type ctProbe struct{ synced, reported int }

func (c *ctProbe) ReportColorTemperatureNow() { c.reported++ }

func (c *ctProbe) SyncColorTemperatureWithLevel(context.Context, uint8) error {
	c.synced++
	return nil
}

var _ levelcontrol.ColorTemperatureCoupling = (*ctProbe)(nil)

// TestSceneRecallOfTheLevel ports matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:873-881
// at 2fc8945be (#applySceneValues): a level that is absent or outside
// MinLevel..MaxLevel is ignored; any other — the current one too — is
// moved to through moveToLevelLogic with only ExecuteIfOff in effect — it
// applies on a light that is off, does not couple the colour temperature
// (:837-839), and invalidates the scene (:404), which the recall then
// makes current again.
func TestSceneRecallOfTheLevel(t *testing.T) {
	d := newDevice(100, false)
	ct := &ctProbe{}
	srv := engineServer(d, ct)
	port := &scenesPort{}
	srv.SetScenes(port)
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrOptions, levelcontrol.OptionCoupleColorTempToLevel); err != nil {
		t.Fatal(err)
	}
	for _, values := range []map[datatype.AttributeID]uint64{
		{},
		{lvldef.AttrCurrentLevel: 0},   // below MinLevel 1
		{lvldef.AttrCurrentLevel: 255}, // above MaxLevel 254
	} {
		srv.MatterApplySceneValues(context.Background(), values, 0)
		if l := level(t, srv); l != 100 {
			t.Errorf("recalling %v moved the level to %d", values, l)
		}
	}
	if n := port.take(); n != 0 {
		t.Errorf("an ignored recall invalidated the scene %d times", n)
	}
	// The current level is recalled, not ignored (matter.js #5149).
	srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 100}, 0)
	if l, n := level(t, srv), port.take(); l != 100 || n != 1 {
		t.Errorf("recalling the current level: level %d, invalidated %d times, want 100 and 1", l, n)
	}
	srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 200}, 0)
	if l := level(t, srv); l != 200 {
		t.Errorf("recalling level 200 on a light that is off: level %d", l)
	}
	if ct.synced != 0 {
		t.Errorf("the recall coupled the colour temperature %d times", ct.synced)
	}
	if n := port.take(); n != 1 {
		t.Errorf("the recall invalidated the scene %d times, want 1", n)
	}

	// On the hand-off path the level reaches the port as a MoveToLevel
	// with ExecuteIfOff, over the scene's transition in whole tenths.
	native, dev := nativeServer(100, false, true, levelcontrol.NativeConfig{})
	native.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 0}, 1000)
	wantLog(t, dev)
	native.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 50}, 1550)
	wantLog(t, dev, "ramp 50 1.5s false")
}

// TestSceneRecallAtTheCurrentLevel ports matter.js
// packages/node/test/behaviors/level-control/LevelControlScenesTest.ts
// "stops a transition away from the scene level when the scene is
// recalled" and "leaves an off device off when a recalled scene holds the
// current level" (at 2fc8945be, #5149): a recall at the current level
// goes through moveToLevelLogic, which ends the running transition with
// RemainingTime 0, and switches nothing.
func TestSceneRecallAtTheCurrentLevel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(100, true)
		srv := engineServer(d, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(20))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 100 {
			t.Fatalf("level %d before the first step, want 100", l)
		}
		if err := srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 100}, 0); err != nil {
			t.Fatal(err)
		}
		if r := remaining(t, srv); r != 0 {
			t.Errorf("RemainingTime %d after the recall, want 0", r)
		}
		sleep(2500 * time.Millisecond)
		if l := level(t, srv); l != 100 {
			t.Errorf("level %d after the recall, want the scene's 100", l)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		d := newDevice(100, false)
		srv := engineServer(d, nil)
		if err := srv.MatterApplySceneValues(context.Background(), map[datatype.AttributeID]uint64{lvldef.AttrCurrentLevel: 100}, 1000); err != nil {
			t.Fatal(err)
		}
		sleep(1100 * time.Millisecond)
		if l, on := d.state(); l != 100 || on {
			t.Errorf("level %d on %v, want 100 and off", l, on)
		}
	})
}
