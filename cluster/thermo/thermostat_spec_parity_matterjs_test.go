// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestServerMatchesTheGeneratedDefinition holds 44 of the selections the
// server serves against matter.js thermostat-cluster.element.ts
// (spectest.CheckServer): HEAT, COOL, HEAT+COOL and HEAT+COOL+AUTO, each
// alone and with LTNE; OCC; PRES; OCC and PRES; MSCH; PRES and MSCH; TEVT;
// TEVT, OCC, PRES and MSCH; PRES and TSUGGEST; TEVT, PRES and TSUGGEST.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for _, base := range []tdef.Feature{
		tdef.FeatureHeating,
		tdef.FeatureCooling,
		tdef.FeatureHeating | tdef.FeatureCooling,
		tdef.FeatureHeating | tdef.FeatureCooling | tdef.FeatureAutoMode,
	} {
		for _, f := range []tdef.Feature{
			base, base | tdef.FeatureLocalTemperatureNotExposed, base | tdef.FeatureOccupancy,
			base | tdef.FeaturePresets, base | tdef.FeatureOccupancy | tdef.FeaturePresets,
			base | tdef.FeatureMatterScheduleConfiguration, base | tdef.FeaturePresets | tdef.FeatureMatterScheduleConfiguration,
			base | tdef.FeatureEvents,
			base | tdef.FeatureEvents | tdef.FeatureOccupancy | tdef.FeaturePresets | tdef.FeatureMatterScheduleConfiguration,
			base | tdef.FeaturePresets | tdef.FeatureThermostatSuggestions,
			base | tdef.FeatureEvents | tdef.FeaturePresets | tdef.FeatureThermostatSuggestions,
		} {
			cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
			cfg.Features = f
			cfg.NumberOfPresets = 1
			cfg.PresetTypes = []tdef.PresetTypeStruct{{PresetScenario: tdef.PresetScenarioOccupied, NumberOfPresets: 1}}
			mode := tdef.SystemModeHeat
			if f&tdef.FeatureHeating == 0 {
				mode = tdef.SystemModeCool
			}
			cfg.ScheduleTypes = []tdef.ScheduleTypeStruct{{SystemMode: mode, NumberOfSchedules: 1, ScheduleTypeFeatures: tdef.ScheduleTypeFeaturesSupportsSetpoints}}
			cfg.NumberOfSchedules, cfg.NumberOfScheduleTransitions = 1, 1
			srv, err := thermo.NewThermostat(cfg)
			if err != nil {
				t.Fatalf("features 0x%X: %v", f, err)
			}
			spectest.CheckServer(t, srv, tdef.Definition(versiontest.Profile()), uint32(f))
		}
	}
}

// TestFeaturesTheServerDoesNotServeAreRefused pins the refusal of a
// feature whose elements the server does not serve — Setback, which
// matter.js refuses — and of the suggestions without Presets ("[PRES]",
// connectedhomeip's ThermostatCluster.h:82 static_assert at 043d5633) —
// with ErrFeatures.
// MatterScheduleConfiguration (released in matter.js since #5044), the events
// (behind a forward gate in matter.js) and the suggestions are served
// (schedules.go, events.go, suggestions.go).
func TestFeaturesTheServerDoesNotServeAreRefused(t *testing.T) {
	t.Parallel()
	for _, f := range []tdef.Feature{tdef.FeatureSetback, tdef.FeatureThermostatSuggestions} {
		cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
		cfg.Features |= f
		if _, err := thermo.NewThermostat(cfg); !errors.Is(err, thermo.ErrFeatures) {
			t.Errorf("feature 0x%X: New error %v, want ErrFeatures", uint32(f), err)
		}
	}
	if _, err := thermo.NewThermostat(thermo.ThermostatConfig{Version: versiontest.Profile()}); err == nil {
		t.Error("NewThermostat accepted an empty configuration")
	}
}

// TestWritesThroughTheDefinition pins what the definition answers ahead of
// the server's rules: LocalTemperatureCalibration ("RW VM", plain state in
// matter.js) is writable; FanOnly is a SystemMode a heating-only thermostat
// accepts; SystemMode Auto needs AUTO; a setpoint of an absent feature is
// UNSUPPORTED_ATTRIBUTE; SetpointRaiseLower takes the generated request.
func TestWritesThroughTheDefinition(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newHeatOnly()
	if _, err := srv.MatterWrite(ctx, tdef.AttrLocalTemperatureCalibration, int8(-5)); err != nil {
		t.Fatalf("LocalTemperatureCalibration: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperatureCalibration); v != int8(-5) {
		t.Errorf("LocalTemperatureCalibration = %v, want -5", v)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeFanOnly)); err != nil {
		t.Errorf("SystemMode FanOnly: %v", err)
	}
	for _, c := range []struct {
		attr  datatype.AttributeID
		value any
		want  contract.Status
	}{
		{tdef.AttrSystemMode, uint8(tdef.SystemModeAuto), contract.StatusConstraintError},
		{tdef.AttrOccupiedCoolingSetpoint, int16(2500), contract.StatusUnsupportedAttribute},
		{tdef.AttrAbsMinHeatSetpointLimit, int16(700), contract.StatusUnsupportedWrite},
		{tdef.AttrControlSequenceOfOperation, uint8(9), contract.StatusConstraintError},
	} {
		_, err := srv.MatterWrite(ctx, c.attr, c.value)
		if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != c.want {
			t.Errorf("write 0x%04X = %v: %v, want status 0x%02X", c.attr, c.value, err, c.want)
		}
	}
	for _, req := range []any{
		tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5},
		&tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5},
	} {
		if _, err := srv.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, req); err != nil {
			t.Fatalf("SetpointRaiseLower(%T): %v", req, err)
		}
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint); v != int16(2100) {
		t.Errorf("OccupiedHeatingSetpoint = %v, want 2100 after two raises of 0.5 °C", v)
	}
	_, err := srv.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, (*tdef.SetpointRaiseLowerRequest)(nil))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Errorf("SetpointRaiseLower(nil): %v, want INVALID_COMMAND", err)
	}
}
