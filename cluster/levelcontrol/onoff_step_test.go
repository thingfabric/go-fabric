// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// notifyingOnOff is an On/Off cluster that tells its changes, as an
// onoff.Server does: every SetOnOff notifies before it returns. It applies
// no OnLevel itself.
type notifyingOnOff struct {
	mu        sync.Mutex
	on        bool
	switches  []bool
	listeners []func(context.Context, contract.Change)
}

func (o *notifyingOnOff) OnOff() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.on
}

func (o *notifyingOnOff) SetOnOff(ctx context.Context, on bool) error {
	o.mu.Lock()
	changed := o.on != on
	o.on = on
	o.switches = append(o.switches, on)
	listeners := append([]func(context.Context, contract.Change){}, o.listeners...)
	o.mu.Unlock()
	if changed {
		for _, cb := range listeners {
			cb(ctx, contract.Change{Origin: contract.OriginCommand})
		}
	}
	return nil
}

func (o *notifyingOnOff) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	o.mu.Lock()
	o.listeners = append(o.listeners, cb)
	o.mu.Unlock()
	return func() {}
}

func heldOn(t *testing.T, features lvldef.Feature, level uint8, onOff *notifyingOnOff, onLevel *uint8) *levelcontrol.Server {
	t.Helper()
	return mustServer(levelcontrol.New(levelcontrol.HeldConfig{
		Version:  versiontest.Profile(),
		Features: features, CurrentLevel: &level, OnLevel: onLevel,
		ManageTransitions: true, OnOff: onOff,
	}))
}

// TestOnOffCouplingOfTheLevel ports matter.js
// packages/node/test/behaviors/level-control/LevelControlServerTest.ts
// describe "LevelControl coupling of the On/Off cluster" (at 2fc8945be) by
// meaning: with OO the server reacts to every OnOff change no level
// command made — an Off stops a running transition and reports
// RemainingTime 0 (handleOnOffChange → stopLogic,
// LevelControlServer.ts:786-789) — and not to the switch of a level
// command (#reactToOnOffChange :279-285, #expectOnOffChange :763-765).
func TestOnOffCouplingOfTheLevel(t *testing.T) {
	const both = lvldef.FeatureOnOff | lvldef.FeatureLighting
	t.Run("stops a running transition on an Off command", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{on: true}
			srv := heldOn(t, both, 10, o, nil)
			if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(100))}); err != nil {
				t.Fatal(err)
			}
			sleep(time.Second)
			_ = o.SetOnOff(context.Background(), false)
			at := level(t, srv)
			if remaining(t, srv) != 0 {
				t.Errorf("RemainingTime %d after the Off, want 0", remaining(t, srv))
			}
			sleep(15 * time.Second)
			if after := level(t, srv); after != at {
				t.Errorf("the level moved %d → %d after the Off stopped the transition", at, after)
			}
		})
	})
	t.Run("does not stop a transition whose last step turns the device off", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{on: true}
			srv := heldOn(t, both, 100, o, nil)
			if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(10))}); err != nil {
				t.Fatal(err)
			}
			sleep(2 * time.Second)
			if l := level(t, srv); l != 1 || o.OnOff() {
				t.Errorf("level %d on %v, want 1 and off", l, o.OnOff())
			}
		})
	})
	t.Run("does not apply OnLevel when MoveToLevelWithOnOff turns the device on", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{}
			srv := heldOn(t, both, 50, o, u8(200))
			if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 100, TransitionTime: nullable(u16(10))}); err != nil {
				t.Fatal(err)
			}
			sleep(100 * time.Millisecond)
			// From 50 towards 100 over 1 s: 55 after a tenth, not from 200.
			if l := level(t, srv); l != 55 {
				t.Errorf("level %d a tenth in, want 55: the transition starts from CurrentLevel", l)
			}
			sleep(2 * time.Second)
			if l := level(t, srv); l != 100 || !o.OnOff() {
				t.Errorf("level %d on %v, want 100 and on", l, o.OnOff())
			}
		})
	})
	t.Run("applies OnLevel to an On that no level command made", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{}
			srv := heldOn(t, both, 50, o, u8(200))
			_ = o.SetOnOff(context.Background(), true)
			if l := level(t, srv); l != 200 {
				t.Errorf("level %d after an On, want OnLevel 200", l)
			}
		})
	})
}

// TestOnOffWithoutTheOOFeature ports matter.js LevelControlServerTest.ts
// describe "LevelControl options without the OnOff feature" (at 2fc8945be)
// by meaning: the gate and the "with On/Off" coupling follow the presence
// of the On/Off cluster (#optionsAllowExecution
// LevelControlServer.ts:861-863, #couplesOnOff :833-835), the reaction to its
// changes needs OO (:144-146).
func TestOnOffWithoutTheOOFeature(t *testing.T) {
	t.Run("ignores MoveToLevel while the On/Off cluster of the endpoint is off", func(t *testing.T) {
		o := &notifyingOnOff{}
		srv := heldOn(t, lvldef.FeatureLighting, 50, o, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 120, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 50 {
			t.Errorf("level %d, want 50: the command did not execute", l)
		}
		err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{
			Level: 120, TransitionTime: nullable(u16(0)),
			OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff,
		})
		if err != nil || level(t, srv) != 120 {
			t.Errorf("an ExecuteIfOff override: err %v level %d, want 120", err, level(t, srv))
		}
	})
	t.Run("turns the On/Off cluster on with MoveToLevelWithOnOff above the minimum level", func(t *testing.T) {
		o := &notifyingOnOff{}
		srv := heldOn(t, lvldef.FeatureLighting, 50, o, nil)
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200, TransitionTime: nullable(u16(0))}); err != nil {
			t.Fatal(err)
		}
		if l := level(t, srv); l != 200 || !o.OnOff() {
			t.Errorf("level %d on %v, want 200 and on", l, o.OnOff())
		}
	})
	t.Run("stays off and continues the transition after an Off command during MoveToLevelWithOnOff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &notifyingOnOff{}
			srv := heldOn(t, lvldef.FeatureLighting, 10, o, nil)
			if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 200, TransitionTime: nullable(u16(20))}); err != nil {
				t.Fatal(err)
			}
			sleep(time.Second)
			_ = o.SetOnOff(context.Background(), false)
			sleep(2 * time.Second)
			if l := level(t, srv); l != 200 || o.OnOff() {
				t.Errorf("level %d on %v, want 200 and off", l, o.OnOff())
			}
		})
	})
}

// offDuringWrite is a device whose host write of a step turns the On/Off
// cluster off before it returns, once the level reaches at: an Off that
// arrives while the engine hands a level to the host's port.
type offDuringWrite struct {
	*device
	onOff *notifyingOnOff
	at    uint8
	fired bool
}

func (d *offDuringWrite) MoveToLevel(ctx context.Context, req lvldef.MoveToLevelRequest) error {
	if err := d.device.MoveToLevel(ctx, req); err != nil {
		return err
	}
	if !d.fired && req.Level >= d.at {
		d.fired = true
		return d.onOff.SetOnOff(ctx, false)
	}
	return nil
}

// TestOffDuringAStepsHostWriteStopsTheTransition: matter.js skips only
// the OnOff change of the level command's own transaction
// (LevelControlServer.ts #reactToOnOffChange :279-282, handleOnOffChange's
// doc :770-773 at 2fc8945be); every other Off stops the transition
// (:786-789). An Off told while a step's host write runs is not dropped:
// the transition ends after that step and reports RemainingTime 0.
func TestOffDuringAStepsHostWriteStopsTheTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &notifyingOnOff{on: true}
		d := &offDuringWrite{device: newDevice(10, true), onOff: o, at: 50}
		srv := mustServer(levelcontrol.New(levelcontrol.PortConfig{
			Version: versiontest.Profile(),
			Source:  d, Features: lvldef.FeatureOnOff | lvldef.FeatureLighting,
			Transitions: &levelcontrol.Transitions{OnOff: o},
		}))
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(100))}); err != nil {
			t.Fatal(err)
		}
		sleep(5 * time.Second)
		if !d.fired {
			t.Fatal("no step reached the level that turns the device off")
		}
		at := level(t, srv)
		if r := remaining(t, srv); r != 0 {
			t.Errorf("RemainingTime %d after the Off, want 0", r)
		}
		sleep(10 * time.Second)
		if after := level(t, srv); after != at || after == 200 {
			t.Errorf("the level moved %d → %d after the Off during a step's host write", at, after)
		}
	})
}
