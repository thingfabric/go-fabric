// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"

	whmdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/datatype"
)

// heaterStep is one expectation of a replayed certification sequence.
type heaterStep struct {
	step    string
	do      func(t *testing.T, w *demoWaterHeater)
	demand  bool // HeatDemand non-zero
	boost   whmdef.BoostStateEnum
	percent int // TankPercentage; -1 skips the check
}

// builtHeater is a water heater with its device built.
func builtHeater(t *testing.T) *demoWaterHeater {
	t.Helper()
	w := newDemoWaterHeater("test heater")
	if _, err := w.device(t.Context(), bridged(at16, "waterheater", w.name)); err != nil {
		t.Fatal(err)
	}
	return w
}

func trigger(ctx context.Context, code uint64) func(*testing.T, *demoWaterHeater) {
	return func(t *testing.T, w *demoWaterHeater) {
		t.Helper()
		if !w.testEventTrigger(ctx, code) {
			t.Fatalf("trigger 0x%016X not handled", code)
		}
	}
}

func invoke(cmd datatype.CommandID, fields any) func(*testing.T, *demoWaterHeater) {
	return func(t *testing.T, w *demoWaterHeater) {
		t.Helper()
		if _, err := w.whm.Underlying().MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields); err != nil {
			t.Fatalf("invoke 0x%02X: %v", cmd, err)
		}
	}
}

func boostFor(seconds uint32, percent, reheat *uint8) func(*testing.T, *demoWaterHeater) {
	return invoke(whmdef.CmdBoost, whmdef.BoostRequest{BoostInfo: whmdef.WaterHeaterBoostInfoStruct{Duration: seconds, TargetPercentage: percent, TargetReheat: reheat}})
}

func replay(t *testing.T, w *demoWaterHeater, steps []heaterStep) {
	t.Helper()
	for _, s := range steps {
		s.do(t, w)
		st := w.whm.Get(t.Context())
		if (st.HeatDemand != 0) != s.demand || st.BoostState != s.boost || (s.percent >= 0 && int(st.TankPercentage) != s.percent) {
			t.Errorf("step %s: demand 0x%02X, boost %d, tank %d%%; want demand %v, boost %d, tank %d%%",
				s.step, st.HeatDemand, st.BoostState, st.TankPercentage, s.demand, s.boost, s.percent)
		}
	}
}

// TestWaterHeaterTankPercentSequence replays TC_EWATERHTR_2_3.py (steps
// 4-14, connectedhomeip at 043d5633) against the daemon's tank
// model: a TargetPercentage boost, draw-offs to 76 % and 57 %, and a
// TargetReheat boost that resumes heating only below its reheat level.
func TestWaterHeaterTankPercentSequence(t *testing.T) {
	t.Parallel()
	w := builtHeater(t)
	hundred, reheat := uint8(100), uint8(65)
	active, inactive := whmdef.BoostStateActive, whmdef.BoostStateInactive
	replay(t, w, []heaterStep{
		{"4", trigger(t.Context(), triggerWaterHeaterInstallation), false, inactive, 0},
		{"5", boostFor(600, &hundred, nil), true, active, 0},
		{"6", trigger(t.Context(), triggerWaterTemperature61C), false, active, 100},
		{"7", trigger(t.Context(), triggerDrawOffHotWater), true, active, 76},
		{"8", invoke(whmdef.CmdCancelBoost, whmdef.CancelBoostRequest{}), false, inactive, 76},
		{"9", boostFor(400, &hundred, &reheat), true, active, 76},
		{"10", trigger(t.Context(), triggerWaterTemperature61C), false, active, 100},
		{"11", trigger(t.Context(), triggerDrawOffHotWater), false, active, 76},
		{"12", trigger(t.Context(), triggerDrawOffHotWater), true, active, 57},
		{"13", invoke(whmdef.CmdCancelBoost, whmdef.CancelBoostRequest{}), false, inactive, 57},
		{"14", trigger(t.Context(), triggerWaterHeaterInstallationClear), false, inactive, 57},
	})
	w.mu.Lock()
	w.stopTimerLocked()
	w.mu.Unlock()
}

// TestWaterHeaterModeAndBoostSequence replays the mode, temperature and
// one-shot steps of TC_EWATERHTR_2_2.py (steps 4-12, 26): Manual mode
// heats until the water reaches 60 °C, Off stops, a one-shot boost ends
// when its duration runs out or the water reaches its target, and a
// CancelBoost without a boost changes nothing.
func TestWaterHeaterModeAndBoostSequence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := builtHeater(t)
		yes := true
		active, inactive := whmdef.BoostStateActive, whmdef.BoostStateInactive
		replay(t, w, []heaterStep{
			{"4", trigger(t.Context(), triggerWaterHeaterInstallation), false, inactive, -1},
			{"5", trigger(t.Context(), triggerWaterHeaterManual), true, inactive, -1},
			{"6", trigger(t.Context(), triggerWaterTemperature61C), false, inactive, -1},
			{"7", trigger(t.Context(), triggerWaterTemperature20C), true, inactive, -1},
			{"8", trigger(t.Context(), triggerWaterHeaterOff), false, inactive, -1},
			{"9", invoke(whmdef.CmdBoost, whmdef.BoostRequest{BoostInfo: whmdef.WaterHeaterBoostInfoStruct{Duration: 5, OneShot: &yes}}), true, active, -1},
			{"10", func(*testing.T, *demoWaterHeater) { time.Sleep(6 * time.Second); synctest.Wait() }, false, inactive, -1},
			{"11", invoke(whmdef.CmdBoost, whmdef.BoostRequest{BoostInfo: whmdef.WaterHeaterBoostInfoStruct{Duration: 600, OneShot: &yes}}), true, active, -1},
			// The one-shot boost ends when the water reaches its target.
			{"12", trigger(t.Context(), triggerWaterTemperature61C), false, inactive, -1},
			{"26", invoke(whmdef.CmdCancelBoost, whmdef.CancelBoostRequest{}), false, inactive, -1},
		})
		if trigger := uint64(0x0094_0000_0000_00FF); w.testEventTrigger(t.Context(), trigger) {
			t.Error("an unknown water heater trigger was handled")
		}
	})
}
