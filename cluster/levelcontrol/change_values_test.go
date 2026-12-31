// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package levelcontrol_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/onoff"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAListenerMayCommandTheServer: a listener told a command's level or a
// step's sends the server a command and returns. Neither the engine nor the
// command queue is held while it runs.
func TestAListenerMayCommandTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		level := uint8(1)
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), Features: lvldef.FeatureLighting, CurrentLevel: &level, ManageTransitions: true,
		}))
		stops := 0
		defer srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			if _, ok := c.Value(lvldef.AttrCurrentLevel); !ok {
				return
			}
			stops++
			if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
				t.Error(err)
			}
		})()
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100}); err != nil {
			t.Fatal(err)
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(20))}); err != nil {
			t.Fatal(err)
		}
		sleep(3 * time.Second)
		if stops != 2 {
			t.Errorf("%d changes of the level, want the command's and the one step the listener stopped the transition at", stops)
		}
	})
}

// TestTheChangeAfterARestoreStartsFromTheRestoredLevel: the level the start-up
// rule left is the one the next change replaces, and going back to the kept one
// is a change.
func TestTheChangeAfterARestoreStartsFromTheRestoredLevel(t *testing.T) {
	t.Parallel()
	srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting}))
	if err := srv.RestoreAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(120), lvldef.AttrStartUpCurrentLevel: uint8(80)}); err != nil {
		t.Fatal(err)
	}
	var told []contract.Change
	defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c) })()
	if err := srv.SetAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(120)}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 {
		t.Fatalf("%d changes, want one", len(told))
	}
	if old, _ := told[0].Old(lvldef.AttrCurrentLevel); old != uint8(80) {
		t.Errorf("the change replaced %v, want 80", old)
	}
}

// blockedChange makes the next change of srv wait in a listener until release is
// called; waiting returns once it waits there.
func blockedChange(srv contract.AttributeChangeNotifier) (waiting, release func()) {
	reached, free := make(chan struct{}), make(chan struct{})
	once := sync.Once{}
	srv.OnAttributeChange(func(context.Context, contract.Change) {
		once.Do(func() {
			close(reached)
			<-free
		})
	})
	return func() { <-reached }, func() { close(free) }
}

// TestCloseLeavesNoTimer: MatterClose drops the report the quieter holds back
// with its timer, also while a listener keeps the server's queue, and what waits
// in the queue arms none that outlives the listener.
func TestCloseLeavesNoTimer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Unix(1000, 0))
		level := uint8(1)
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), CurrentLevel: &level, ManageTransitions: true, Clock: clk,
		}))
		set := func(level uint8) {
			if err := srv.SetAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: level}); err != nil {
				t.Error(err)
			}
		}
		reports := 0
		srv.OnAttributeReport(func(context.Context, contract.Change) { reports++ })
		set(10) // reported at once
		set(20) // held back
		if clk.Pending() != 1 || reports != 1 {
			t.Fatalf("%d timers and %d reports before the close, want one each", clk.Pending(), reports)
		}
		waiting, release := blockedChange(srv)
		go set(30)
		waiting()
		if err := srv.MatterClose(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after MatterClose, want none", n)
		}
		release()
		synctest.Wait()
		if n := clk.Pending(); n != 0 || reports != 1 {
			t.Errorf("%d timers and %d reports once the listener returned, want none and the first", n, reports)
		}
	})
}

// TestAListenerOfTheColourMayCommandTheLevel: the colour temperature a level
// command moves is told once the command let go of its turn, behind the level.
func TestAListenerOfTheColourMayCommandTheLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		level := uint8(1)
		ct := mustServer(light.New(light.Config{Version: versiontest.Profile(), MinMireds: 153, MaxMireds: 370, InitialMireds: 370}))
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), Features: lvldef.FeatureLighting, CurrentLevel: &level, ManageTransitions: true,
			Options: levelcontrol.OptionCoupleColorTempToLevel, ColorTemperature: ct,
		}))
		var told []string
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if _, ok := c.Value(lvldef.AttrCurrentLevel); ok {
				told = append(told, "level")
			}
		})
		ct.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			if _, ok := c.Value(ccdef.AttrColorTemperatureMireds); !ok {
				return
			}
			told = append(told, "colour")
			if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
				t.Error(err)
			}
		})
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 100}); err != nil {
			t.Fatal(err)
		}
		if err := invoke(t, srv, lvldef.CmdMoveToLevel, lvldef.MoveToLevelRequest{Level: 200, TransitionTime: nullable(u16(20))}); err != nil {
			t.Fatal(err)
		}
		sleep(3 * time.Second)
		if want := []string{"level", "colour", "level", "colour"}; !slices.Equal(told, want) {
			t.Errorf("told %v, want %v: the command's and the one step the listener stopped the transition at", told, want)
		}
		if err := ct.SyncColorTemperatureWithLevel(context.Background(), 254); err != nil {
			t.Fatal(err)
		}
		if len(told) != 5 {
			t.Errorf("told %v: a colour temperature moved on its own is told by its server", told)
		}
	})
}

// onOffBeside is an On/Off cluster as the LevelControl of its endpoint has it.
type onOffBeside struct{ *onoff.Server }

func (o onOffBeside) SetOnOff(ctx context.Context, on bool) error { return o.Switch(ctx, on) }

// TestAListenerOfOnOffMayCommandTheLevel: the switch a level command or a step
// makes is told once the operation let go of its turn. One that switches on is
// told ahead of the level, one that switches off at the minimum behind it, as
// matter.js orders the clusters of one transaction by their first write, `#startWrite`
// (packages/node/src/behavior/state/managed/Datasource.ts:1554-1558 at 2fc8945be).
// The switch-off is written by `#coupleOnCommit`
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:722-765 at
// 2fc8945be).
func TestAListenerOfOnOffMayCommandTheLevel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		level := uint8(1)
		oo, err := onoff.New(onoff.Config{Version: versiontest.Profile(), Features: onoffdef.FeatureLighting})
		if err != nil {
			t.Fatal(err)
		}
		srv := mustServer(levelcontrol.New(levelcontrol.HeldConfig{
			Version: versiontest.Profile(), Features: lvldef.FeatureOnOff | lvldef.FeatureLighting, CurrentLevel: &level, ManageTransitions: true,
			OnOff: onOffBeside{oo},
		}))
		var mu sync.Mutex
		var told []string
		note := func(what string, v any) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, fmt.Sprint(what, " ", v))
		}
		expect := func(what string, want ...string) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(told, want) {
				t.Errorf("%s: told %v, want %v", what, told, want)
			}
			told = nil
		}
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			if v, ok := c.Value(lvldef.AttrCurrentLevel); ok {
				note("level", v)
			}
		})
		oo.OnAttributeChange(func(ctx context.Context, c contract.Change) {
			v, ok := c.Value(onoffdef.AttrOnOff)
			if !ok {
				return
			}
			note("on", v)
			if _, err := srv.MatterInvoke(ctx, lvldef.CmdStop, lvldef.StopRequest{}); err != nil {
				t.Error(err)
			}
		})
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 100}); err != nil {
			t.Fatal(err)
		}
		expect("on at once", "on true", "level 100")
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1}); err != nil {
			t.Fatal(err)
		}
		expect("off at once", "level 1", "on false")
		if err := srv.SetAttributes(context.Background(), specbase.Values{lvldef.AttrCurrentLevel: uint8(3)}); err != nil {
			t.Fatal(err)
		}
		oo.Set(context.Background(), true)
		expect("the host's own sets", "level 3", "on true")
		if err := invoke(t, srv, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 1, TransitionTime: nullable(u16(2))}); err != nil {
			t.Fatal(err)
		}
		expect("before the first step")
		sleep(time.Second)
		expect("off at the last step", "level 2", "level 1", "on false")
	})
}
