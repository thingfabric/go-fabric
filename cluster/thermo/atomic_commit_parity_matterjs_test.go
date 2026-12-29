// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of the "CommitWrite of more than one attribute (§7.15.6.4.2)"
// cases of matter.js packages/node/test/behaviors/thermostat/AtomicWriteHandlerTest.ts
// at 2fc8945be (:423-549), on a thermostat serving Presets and Schedules
// (createPresetsAndSchedulesNode, :191-221).
//
// matter.js stages each value through AtomicWriteHandler.writeAttribute
// (stageAs, AtomicWriteHandlerTest.ts:103-110), which runs the server's own
// check of a Schedules value (schedules$AtomicChanging) but not the
// schema's, so a TransitionTime of 1440 is refused at the commit only
// (AtomicWriteHandlerTest.ts:532-541); the port stages Presets and a valid
// Schedules list through the server's write (MatterWrite, the peer's context)
// and the one value the write would refuse — a TransitionTime of 1440 — on
// the atomic-write state directly, which is why the port runs in the package.
//
// "validates an attribute once the other pending attributes are staged"
// observes, in matter.js, that a presets$AtomicChanged observer reads the
// Schedules staged in the same unit; the Go server has no such observer,
// and the commit's reading of the staged Schedules is the Presets
// $AtomicChanged check (#validatePresetCommit, ThermostatServer.ts:2016-2064,
// its schedules half :2032-2049, at 2fc8945be): a preset the stored
// schedule names may go when the unit's staged Schedules no longer name it,
// and may not when they do — then the staged Schedules themselves,
// validated against the unit's Presets, are refused too
// (SchedulesAtomicWriteTest.ts:514-533 at 2fc8945be).
package thermo

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// presetsAndSchedulesServer is createPresetsAndSchedulesNode: HEAT, COOL,
// AUTO, PRES and MSCH; presets of the Occupied (5) and Unoccupied (1)
// types, the one stored preset built in with handle 01; one Heat schedule
// type of two schedules with setpoints, two transitions in all, no
// per-day limit, no schedules. extra edits the configuration.
func presetsAndSchedulesServer(t *testing.T, extra ...func(*ThermostatConfig)) *ThermostatServer {
	t.Helper()
	deadband := int8(25)
	cool, heat := int16(2600), int16(2000)
	cfg := ThermostatConfig{
		Version:                 versiontest.Profile(),
		Features:                tdef.FeatureHeating | tdef.FeatureCooling | tdef.FeatureAutoMode | tdef.FeaturePresets | tdef.FeatureMatterScheduleConfiguration,
		AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000,
		AbsMinCoolSetpointLimit: 1600, AbsMaxCoolSetpointLimit: 3200,
		InitialHeatingSetpoint: 2000, InitialCoolingSetpoint: 2600,
		MinSetpointDeadBand: &deadband,
		NumberOfPresets:     5,
		PresetTypes: []tdef.PresetTypeStruct{
			{PresetScenario: tdef.PresetScenarioOccupied, NumberOfPresets: 5},
			{PresetScenario: tdef.PresetScenarioUnoccupied, NumberOfPresets: 1},
		},
		Presets: []tdef.PresetStruct{{
			PresetHandle: spec.ValueOf([]byte{0x01}), PresetScenario: tdef.PresetScenarioOccupied,
			CoolingSetpoint: &cool, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(true),
		}},
		ScheduleTypes: []tdef.ScheduleTypeStruct{{
			SystemMode: tdef.SystemModeHeat, NumberOfSchedules: 2, ScheduleTypeFeatures: tdef.ScheduleTypeFeaturesSupportsSetpoints,
		}},
		NumberOfSchedules: 2, NumberOfScheduleTransitions: 2,
	}
	for _, e := range extra {
		e(&cfg)
	}
	s, err := NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// peerContext is the request context of node 1 on fabric 1 with every
// privilege, invoking on endpoint 1 — matter.js's invokeAs, which holds
// Manage (AtomicWriteHandlerTest.ts:121-136).
func peerContext() context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 1, FabricFiltered: true})
	ctx = im.WithAuthority(ctx, func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
		return contract.StatusSuccess
	})
	return im.WithCommandPath(ctx, im.ConcreteCommandPath{Endpoint: 1, Cluster: tdef.ClusterID, Command: tdef.CmdAtomicRequest})
}

func atomicAs(t *testing.T, s *ThermostatServer, requestType tdef.AtomicRequestTypeEnum, attrs []datatype.AttributeID) tdef.AtomicResponse {
	t.Helper()
	req := tdef.AtomicRequestRequest{RequestType: requestType, AttributeRequests: attrs}
	if requestType == tdef.AtomicRequestTypeBeginWrite {
		timeout := uint16(5000)
		req.Timeout = &timeout
	}
	v, err := s.MatterInvoke(peerContext(), tdef.CmdAtomicRequest, req)
	if err != nil {
		t.Fatal(err)
	}
	return v.(tdef.AtomicResponse)
}

// scheduleAt is matter.js's schedule(transitionTime)
// (AtomicWriteHandlerTest.ts:112-119).
func scheduleAt(minute uint16) tdef.ScheduleStruct {
	heat := int16(2000)
	return tdef.ScheduleStruct{
		ScheduleHandle: spec.NullOf[[]byte](), SystemMode: tdef.SystemModeHeat, BuiltIn: spec.NullOf[bool](),
		Transitions: []tdef.ScheduleTransitionStruct{{DayOfWeek: tdef.ScheduleDayOfWeekMonday, TransitionTime: minute, HeatingSetpoint: &heat}},
	}
}

// usesPreset2 is schedule 01, Heat, switching to preset 02 on Monday at
// 06:00.
func usesPreset2() tdef.ScheduleStruct {
	return tdef.ScheduleStruct{
		ScheduleHandle: spec.ValueOf([]byte{0x01}), SystemMode: tdef.SystemModeHeat, BuiltIn: spec.ValueOf(false),
		Transitions: []tdef.ScheduleTransitionStruct{{DayOfWeek: tdef.ScheduleDayOfWeekMonday, TransitionTime: 360, PresetHandle: &[]byte{0x02}}},
	}
}

// scheduleWithHandle1 is scheduleAt(minute) as schedule 01.
func scheduleWithHandle1(minute uint16) tdef.ScheduleStruct {
	sc := scheduleAt(minute)
	sc.ScheduleHandle = spec.ValueOf([]byte{0x01})
	return sc
}

// newUnoccupiedPreset is newPreset({presetScenario: Unoccupied}).
func newUnoccupiedPreset() tdef.PresetStruct {
	cool, heat := int16(2600), int16(2000)
	return tdef.PresetStruct{
		PresetHandle: spec.NullOf[[]byte](), PresetScenario: tdef.PresetScenarioUnoccupied,
		CoolingSetpoint: &cool, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(false),
	}
}

func stage(t *testing.T, s *ThermostatServer, attr datatype.AttributeID, v any) {
	t.Helper()
	if _, err := s.MatterWrite(peerContext(), attr, v); err != nil {
		t.Fatalf("staging 0x%04X: %v", attr, err)
	}
}

func wantStatuses(t *testing.T, got tdef.AtomicResponse, command contract.Status, entries ...tdef.AtomicAttributeStatusStruct) {
	t.Helper()
	if got.StatusCode != command || len(got.AttributeStatus) != len(entries) {
		t.Fatalf("AtomicResponse %+v, want %d with %+v", got, command, entries)
	}
	for i := range entries {
		if got.AttributeStatus[i] != entries[i] {
			t.Errorf("AtomicResponse %+v, want %d with %+v", got, command, entries)
			return
		}
	}
}

func TestParityMatterJS_AtomicWriteHandlerCommitTest(t *testing.T) {
	presetsAttr, schedulesAttr := tdef.AttrPresets, tdef.AttrSchedules
	both := []datatype.AttributeID{presetsAttr, schedulesAttr}
	ok := func(attr datatype.AttributeID) tdef.AtomicAttributeStatusStruct {
		return tdef.AtomicAttributeStatusStruct{AttributeId: attr, StatusCode: contract.StatusSuccess}
	}

	t.Run("applies every pending write when all of them succeed", func(t *testing.T) {
		s := presetsAndSchedulesServer(t)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, presetsAttr, append(s.Presets(), newUnoccupiedPreset()))
		stage(t, s, schedulesAttr, []tdef.ScheduleStruct{scheduleAt(360)})
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, both), contract.StatusSuccess, ok(presetsAttr), ok(schedulesAttr))
		presets := s.Presets()
		if len(presets) != 2 || len(presets[1].PresetHandle.Value) != 16 || presets[1].BuiltIn.Value {
			t.Errorf("presets %+v, want the added one with a 16-byte handle, not built in", presets)
		}
		if sc := s.Schedules(); len(sc) != 1 || sc[0].Transitions[0].TransitionTime != 360 {
			t.Errorf("schedules %+v, want one at 360", sc)
		}
	})

	t.Run("reports an attribute the peer did not write as SUCCESS, in the CommitWrite request's order", func(t *testing.T) {
		s := presetsAndSchedulesServer(t)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, schedulesAttr, []tdef.ScheduleStruct{scheduleAt(360)})
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, []datatype.AttributeID{schedulesAttr, presetsAttr}), contract.StatusSuccess, ok(schedulesAttr), ok(presetsAttr))
		if len(s.Presets()) != 1 || len(s.Schedules()) != 1 {
			t.Errorf("presets %d schedules %d, want 1 and 1", len(s.Presets()), len(s.Schedules()))
		}
	})

	t.Run("validates an attribute once the other pending attributes are staged", func(t *testing.T) {
		withPresetSchedules := func(cfg *ThermostatConfig) {
			cool, heat := int16(2600), int16(2000)
			cfg.Presets = append(cfg.Presets, tdef.PresetStruct{
				PresetHandle: spec.ValueOf([]byte{0x02}), PresetScenario: tdef.PresetScenarioUnoccupied,
				CoolingSetpoint: &cool, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(false),
			})
			cfg.ScheduleTypes[0].ScheduleTypeFeatures |= tdef.ScheduleTypeFeaturesSupportsPresets
			cfg.Schedules = []tdef.ScheduleStruct{usesPreset2()}
		}
		withoutPreset2 := func(s *ThermostatServer) []tdef.PresetStruct { return s.Presets()[:1] }

		// The staged Schedules no longer name preset 02: it goes.
		s := presetsAndSchedulesServer(t, withPresetSchedules)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, presetsAttr, withoutPreset2(s))
		stage(t, s, schedulesAttr, []tdef.ScheduleStruct{scheduleWithHandle1(360)})
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, both), contract.StatusSuccess, ok(presetsAttr), ok(schedulesAttr))
		if len(s.Presets()) != 1 || len(s.Schedules()) != 1 || s.Schedules()[0].Transitions[0].PresetHandle != nil {
			t.Errorf("presets %+v schedules %+v, want preset 02 gone with its reference", s.Presets(), s.Schedules())
		}

		// The staged Schedules still name it: both refused.
		s = presetsAndSchedulesServer(t, withPresetSchedules)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, schedulesAttr, []tdef.ScheduleStruct{usesPreset2()})
		stage(t, s, presetsAttr, withoutPreset2(s))
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, both), contract.StatusFailure,
			tdef.AtomicAttributeStatusStruct{AttributeId: presetsAttr, StatusCode: contract.StatusInvalidInState},
			tdef.AtomicAttributeStatusStruct{AttributeId: schedulesAttr, StatusCode: contract.StatusConstraintError})
		if len(s.Presets()) != 2 || len(s.Schedules()) != 1 {
			t.Errorf("presets %d schedules %d after the refusal, want 2 and 1", len(s.Presets()), len(s.Schedules()))
		}
	})

	t.Run("discards a valid Schedules write when the Presets write fails", func(t *testing.T) {
		s := presetsAndSchedulesServer(t)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, presetsAttr, []tdef.PresetStruct{})
		stage(t, s, schedulesAttr, []tdef.ScheduleStruct{scheduleAt(360)})
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, both), contract.StatusFailure,
			tdef.AtomicAttributeStatusStruct{AttributeId: presetsAttr, StatusCode: contract.StatusConstraintError}, ok(schedulesAttr))
		if len(s.Presets()) != 1 || len(s.Schedules()) != 0 {
			t.Errorf("presets %d schedules %d, want 1 and 0", len(s.Presets()), len(s.Schedules()))
		}
	})

	t.Run("discards a valid Presets write when the Schedules write fails", func(t *testing.T) {
		s := presetsAndSchedulesServer(t)
		atomicAs(t, s, tdef.AtomicRequestTypeBeginWrite, both)
		stage(t, s, presetsAttr, append(s.Presets(), newUnoccupiedPreset()))
		// 1440 by the state, as matter.js's stageAs does: the server's own
		// write would refuse it.
		st := s.atomic.forPeer(s.clk.Now(), atomicPeer{fabricIndex: 1, nodeID: 1})
		st.stageSchedules([]tdef.ScheduleStruct{scheduleAt(1440)})
		wantStatuses(t, atomicAs(t, s, tdef.AtomicRequestTypeCommitWrite, both), contract.StatusFailure,
			ok(presetsAttr), tdef.AtomicAttributeStatusStruct{AttributeId: schedulesAttr, StatusCode: contract.StatusConstraintError})
		if len(s.Presets()) != 1 || len(s.Schedules()) != 0 {
			t.Errorf("presets %d schedules %d, want 1 and 0", len(s.Presets()), len(s.Schedules()))
		}
		if !bytes.Equal(s.Presets()[0].PresetHandle.Value, []byte{0x01}) {
			t.Errorf("presets %+v, want the stored one", s.Presets())
		}
	})
}
