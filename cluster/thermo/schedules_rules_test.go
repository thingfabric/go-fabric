// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// The Schedules write rules no case of matter.js's three Schedules suites
// names, each against the rule it holds the Go server to:
// #validateScheduleWriteRequest and #validateScheduleTransitions in
// matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts at
// effbe2151 (:2666-2780, :2798-2975), the presets getter a peer reads
// (:3169-3195), and AtomicWriteHandler.ts:433-458 (another peer's staged
// value is never seen). The fixtures are schedule-helpers' (the port in
// schedule_helpers_parity_matterjs_test.go).
package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
)

// TestScheduleWriteRules holds the rules matter.js applies per schedule
// and after all of them, over the wire inside an atomic write and by the
// host's SetSchedules.
func TestScheduleWriteRules(t *testing.T) {
	sixOnDays := func(day tdef.ScheduleDayOfWeekBitmap) []tdef.ScheduleTransitionStruct {
		trs := make([]tdef.ScheduleTransitionStruct, 0, 6)
		for i := range 6 {
			trs = append(trs, newScheduleTransition(trDay(day), trTime(uint16(i*60)))) //nolint:gosec // i < 6
		}
		return trs
	}

	t.Run("NumberOfScheduleTransitions bounds each schedule, not the list", func(t *testing.T) {
		// schedule.transitions.length against the limit
		// (#validateScheduleWriteRequest, ThermostatServer.ts:2731-2735); two
		// schedules of six transitions each fit a limit of ten.
		p := schedulesThermostatPair(t, schedulesConfig(5, nil))
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		statusesAre(t, p.writeSchedulesUnchecked(t, p.pair, []tdef.ScheduleStruct{
			newSchedule(scTransitions(sixOnDays(tdef.ScheduleDayOfWeekMonday)...)),
			newSchedule(scTransitions(sixOnDays(tdef.ScheduleDayOfWeekTuesday)...)),
		}), contract.StatusSuccess, contract.StatusSuccess, contract.StatusSuccess)
	})

	t.Run("a schedule type of no schedules exhausts its count", func(t *testing.T) {
		// The type is found (scheduleTypeMap, ThermostatServer.ts:2723-2728);
		// one schedule exceeds its NumberOfSchedules 0 and is
		// RESOURCE_EXHAUSTED (scheduleModeCounts, ThermostatServer.ts:2772-2779).
		p := schedulesThermostatPair(t, withScheduleTypes(schedulesConfig(5, nil),
			autoType(0, tdef.ScheduleTypeFeaturesSupportsPresets|tdef.ScheduleTypeFeaturesSupportsSetpoints)))
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		statusesAre(t, p.writeSchedulesUnchecked(t, p.pair, []tdef.ScheduleStruct{newSchedule()}), contract.StatusSuccess, contract.StatusResourceExhausted)
	})

	t.Run("the count limits come after every schedule's own rules", func(t *testing.T) {
		// newSchedules.length and scheduleModeCounts are checked after the loop
		// (ThermostatServer.ts:2766-2779): the third schedule's unknown preset
		// answers, not the second schedule's count.
		srv := newSchedulesServer(t, schedulesConfig(1, nil))
		wantStatusCode(t, srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{newSchedule(), newSchedule(), newSchedule(scPreset(filled(16, 0xee)))}), contract.StatusConstraintError, "names no preset")
	})

	t.Run("the handle rules come before the schedule type", func(t *testing.T) {
		// scheduleHandle is checked before scheduleTypeMap
		// (ThermostatServer.ts:2692-2721, ThermostatServer.ts:2723-2728): an
		// unknown handle on a schedule of a mode no type names is NOT_FOUND.
		p := schedulesThermostatPair(t, schedulesConfig(5, nil))
		p.atomic(t, p.pair, beginWrite, schedulesAttribute)
		statusesAre(t, p.writeSchedulesUnchecked(t, p.pair, []tdef.ScheduleStruct{newSchedule(scHandle([]byte{0xee}), scMode(tdef.SystemModeOff))}),
			contract.StatusSuccess, contract.StatusNotFound)
	})

	t.Run("a peer's preset references resolve against its own pending Presets", func(t *testing.T) {
		// matter.js's presets getter reads the peer's own
		// pending value (pendingValueForAttributeAndPeer,
		// ThermostatServer.ts:3174-3186, AtomicWriteHandler.ts:449-452): the
		// Presets another peer staged and has not committed are not the
		// writing peer's.
		presetHandle := []byte{0xaa}
		cfg := schedulesConfig(5, nil)
		cfg.Presets = []tdef.PresetStruct{newPreset(withHandle(presetHandle))}
		p := schedulesThermostatPair(t, cfg)
		second := p.secondPeer(t)
		p.atomic(t, p.pair, beginWrite, presetsAttribute)
		if statuses, err := p.writePresets(parityCtx(t), p.pair, []tdef.PresetStruct{}); err != nil || statuses[0].Status != contract.StatusSuccess {
			t.Fatalf("Presets write %+v %v", statuses, err)
		}
		p.atomic(t, second, beginWrite, schedulesAttribute)
		statusesAre(t, p.writeSchedulesUnchecked(t, second, []tdef.ScheduleStruct{
			newSchedule(scTransitions(newScheduleTransition(trPreset(presetHandle)))),
		}), contract.StatusSuccess, contract.StatusSuccess)
	})

	t.Run("a Presets commit reads the stored schedules, not another peer's staged ones", func(t *testing.T) {
		// #validatePresetCommit (ThermostatServer.ts:2034-2049) reads
		// persistedSchedules of the commit's own transaction; another peer's
		// staged Schedules are not in it.
		presetHandle := []byte{0xaa}
		cfg := schedulesConfig(5, []tdef.ScheduleStruct{newSchedule(scHandle([]byte{1}), scTransitions(newScheduleTransition(trPreset(presetHandle))))})
		cfg.Presets = []tdef.PresetStruct{newPreset(withHandle(presetHandle))}
		p := schedulesThermostatPair(t, cfg)
		second := p.secondPeer(t)
		p.atomic(t, second, beginWrite, schedulesAttribute)
		statusesAre(t, p.writeSchedulesUnchecked(t, second, []tdef.ScheduleStruct{newSchedule(scHandle([]byte{1}))}), contract.StatusSuccess, contract.StatusSuccess)
		p.atomic(t, p.pair, beginWrite, presetsAttribute)
		if _, err := p.writePresets(parityCtx(t), p.pair, []tdef.PresetStruct{}); err != nil {
			t.Fatal(err)
		}
		wantAtomic(t, p.atomic(t, p.pair, commitWrite, presetsAttribute), contract.StatusFailure,
			[]tdef.AtomicAttributeStatusStruct{{AttributeId: presetsAttribute, StatusCode: contract.StatusInvalidInState}}, nil)
	})
}

// TestScheduleStagedAsWritten holds the staged Schedules to the value as
// written: matter.js keeps a written value pending unchanged
// (AtomicWriteHandler.ts:272 at effbe2151), checks it "not normalized"
// (ThermostatServer.ts:2977-2980) and resolves a null BuiltIn only when
// it stores the value (#normalizeSchedules, :3014-3020); the holder's
// read of its pending list returns the staged value (the schedules
// getter, :3222-3234).
func TestScheduleStagedAsWritten(t *testing.T) {
	builtIn := []byte{1}
	nullBuiltIn := func(sc *tdef.ScheduleStruct) { sc.BuiltIn = spec.NullOf[bool]() }
	p := schedulesThermostatPair(t, schedulesConfig(5, []tdef.ScheduleStruct{
		newSchedule(scHandle(builtIn), scBuiltIn(true)),
	}))
	p.atomic(t, p.pair, beginWrite, schedulesAttribute)
	statusesAre(t, p.writeSchedulesUnchecked(t, p.pair, []tdef.ScheduleStruct{
		newSchedule(scHandle(builtIn), nullBuiltIn),
		newSchedule(nullBuiltIn),
	}), contract.StatusSuccess, contract.StatusSuccess, contract.StatusSuccess)

	// The holder reads its pending list as written: BuiltIn null.
	pending := p.readSchedules(t, p.pair)
	if len(pending) != 2 || !pending[0].BuiltIn.Null || !pending[1].BuiltIn.Null {
		t.Fatalf("pending schedules %+v, want both with BuiltIn null", pending)
	}

	// The commit resolves it: the stored schedule's BuiltIn, false for a
	// new one.
	wantAtomic(t, p.atomic(t, p.pair, commitWrite, schedulesAttribute), contract.StatusSuccess,
		[]tdef.AtomicAttributeStatusStruct{{AttributeId: schedulesAttribute, StatusCode: contract.StatusSuccess}}, nil)
	stored := p.srv.Schedules()
	if len(stored) != 2 || stored[0].BuiltIn.Null || !stored[0].BuiltIn.Value || stored[1].BuiltIn.Null || stored[1].BuiltIn.Value {
		t.Errorf("stored schedules %+v, want BuiltIn true then false", stored)
	}
}
