// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// TestFanOnOffGatesTheCurrents: the ceiling fan's OnOff powers the motor
// (TC-FAN-4.1): off at the start, the currents are zero; On brings them to
// the settings; Off zeroes them, keeps FanMode and the settings, and
// notifies; a setting written while off moves the setting, not the
// currents; On again restores the currents to the settings.
func TestFanOnOffGatesTheCurrents(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	f := newDemoFan("fan")
	dev, err := f.device(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("fan"), Name: "fan"})
	if err != nil {
		t.Fatal(err)
	}
	var notified atomic.Int32
	f.OnMatterValueChanged(func(context.Context) { notified.Add(1) })
	on := func(v bool) {
		t.Helper()
		cmd := onoffdef.CmdOff
		if v {
			cmd = onoffdef.CmdOn
		}
		if _, err := dev.OnOff().Underlying().MatterInvoke(ctx, cmd, nil); err != nil {
			t.Fatalf("OnOff %v: %v", v, err)
		}
	}
	currents := func(step string, percent, speed uint8) fandef.State {
		t.Helper()
		st := f.FanState(ctx)
		if st.PercentCurrent != percent || st.SpeedCurrent != speed {
			t.Errorf("%s: PercentCurrent %d SpeedCurrent %d, want %d %d", step, st.PercentCurrent, st.SpeedCurrent, percent, speed)
		}
		return st
	}

	high := fandef.FanModeHigh
	if err := f.ApplyFanSettings(ctx, fandef.Patch{FanMode: &high}); err != nil {
		t.Fatal(err)
	}
	currents("off at the start, High set", 0, 0)
	on(true)
	currents("on", 100, fanSpeedMax)

	before := notified.Load()
	on(false)
	st := currents("off", 0, 0)
	if st.FanMode != fandef.FanModeHigh || *st.PercentSetting != 100 || *st.SpeedSetting != fanSpeedMax {
		t.Errorf("off moved the settings: mode %d percent %d speed %d", st.FanMode, *st.PercentSetting, *st.SpeedSetting)
	}
	if notified.Load() == before {
		t.Error("off notified no change")
	}

	if err := f.ApplyFanSettings(ctx, fandef.Patch{PercentSetting: new(spec.ValueOf(uint8(50)))}); err != nil {
		t.Fatal(err)
	}
	st = currents("a setting written while off", 0, 0)
	if *st.PercentSetting != 50 {
		t.Errorf("PercentSetting %d while off, want 50", *st.PercentSetting)
	}
	on(true)
	currents("on again", 50, *st.SpeedSetting)
}

// TestPurifierFanFollowsTheSetting: the air purifier's fan has no OnOff,
// as chip's fan-no-onoff device TC-FAN-3.5 runs on (TC_FAN_3_5.py:24-25).
// The case writes PercentSetting 50, reads PercentCurrent, sends Step
// Increase (TC_FAN_3_5.py:114-115) and asserts PercentCurrent grew
// (:119-121); the ceiling fan holds the currents at zero while its OnOff
// is off. The test drives the purifier's FanControl server the same way.
func TestPurifierFanFollowsTheSetting(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	p := newDemoAirPurifier("purifier")
	d, err := device.NewAirPurifier(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("purifier"), Name: "purifier"}, p.declarations()...)
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Server(fandef.ClusterID)
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(50)); err != nil {
		t.Fatalf("PercentSetting 50: %v", err)
	}
	before := p.FanState(ctx).PercentCurrent
	if before != 50 {
		t.Errorf("PercentCurrent %d after PercentSetting 50, want 50", before)
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease}); err != nil {
		t.Fatalf("Step Increase: %v", err)
	}
	if after := p.FanState(ctx).PercentCurrent; after <= before {
		t.Errorf("PercentCurrent %d after Step Increase from %d, want greater", after, before)
	}
}
