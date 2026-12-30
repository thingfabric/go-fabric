// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
)

// TestCeilingLightRampsThroughTheEngine: the ceiling light cannot ramp, so
// its LevelControl and ColorControl servers run the module's transition
// engine — a level and a colour temperature are readable part-way through
// a transition, RemainingTime is live, and a "with On/Off" command switches
// the dimmer on at once (TC-LVL-2.3 to 6.1, TC-CC-2.2, 6.2, 6.3 run against
// this).
func TestCeilingLightRampsThroughTheEngine(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lamp := newDemoCeilingLight("ceiling")
		d, err := lamp.device(t.Context(), part(at16, "demo:ceiling:test"))
		if err != nil {
			t.Fatal(err)
		}
		lvl, _ := d.Server(lvldef.ClusterID).(*levelcontrol.Server)
		cc, _ := d.Server(0x0300).(*light.ColorControlServer)
		if lvl == nil || cc == nil {
			t.Fatal("the ceiling light mounts no LevelControl or ColorControl server")
		}
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		tenths := uint16(20)
		if _, err := lvl.MatterInvoke(ctx, lvldef.CmdMoveToLevelWithOnOff, lvldef.MoveToLevelWithOnOffRequest{Level: 227, TransitionTime: nullable(&tenths)}); err != nil {
			t.Fatal(err)
		}
		if !lamp.isOn() {
			t.Fatal("MoveToLevelWithOnOff left the light off")
		}
		if v, _ := lvl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrRemainingTime); v != uint16(20) {
			t.Errorf("RemainingTime = %v, want 20", v)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if level, _ := lamp.CurrentLevel(ctx); level < 167 || level > 187 {
			t.Errorf("after 1 s the level is %d, want about 177 (127 → 227 in 2 s)", level)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if level, _ := lamp.CurrentLevel(ctx); level != 227 {
			t.Errorf("after 2 s the level is %d, want 227", level)
		}

		if _, err := cc.MatterInvoke(ctx, ccdef.CmdMoveColorTemperature, ccdef.MoveColorTemperatureRequest{MoveMode: ccdef.MoveModeUp, Rate: 10}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if v, _ := cc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), ccdef.AttrColorTemperatureMireds); v.(uint16) <= 370 || v.(uint16) >= 500 {
			t.Errorf("after 1 s the colour temperature is %v, want on its way from 370 to 500", v)
		}
		// The two optional attributes TC-LVL-2.1, 2.2 and 3.1 read and write are
		// this light's alone.
		for id, want := range map[datatype.AttributeID]any{lvldef.AttrOnOffTransitionTime: uint16(0), lvldef.AttrDefaultMoveRate: uint8(50)} {
			if v, ok := lvl.MatterRead(ctx, id); !ok || v != want {
				t.Errorf("attribute 0x%02X reads %v (%t), want %v", id, v, ok, want)
			}
		}
		_ = cc.MatterClose(context.Background())
		_ = lvl.MatterClose(context.Background())
	})
}

// nullable is a pointer as the nullable request field it stands for: nil
// is null.
func nullable[T any](p *T) spec.Nullable[T] {
	if p == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*p)
}
