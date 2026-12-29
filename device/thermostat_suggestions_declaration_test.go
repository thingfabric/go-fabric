// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// TestThermostatDeclaresSuggestions: ThermostatSuggestions is served
// without a register row, as matter.js serves the feature
// (packages/node/src/behaviors/thermostat/ThermostatServer.ts:2245-2277 at
// 2fc8945be, #setupSuggestions); the
// declaration's Initial gives MaxThermostatSuggestions, and the server
// reads the device's clock (the node's, the system clock outside one),
// trusted from 2025 on as matter.js's hasSynchronizedTime does
// (ThermostatServer.ts:689-691 at 2fc8945be): a suggestion is taken and
// followed without a node (on a node, node's
// TestThermostatSuggestionsOnTheHostClock).
func TestThermostatDeclaresSuggestions(t *testing.T) {
	t.Parallel()
	handle := []byte("Home")
	heat := int16(2100)
	types := []thermostatdef.PresetTypeStruct{{PresetScenario: thermostatdef.PresetScenarioOccupied, NumberOfPresets: 1}}
	presets := []thermostatdef.PresetStruct{{PresetHandle: spec.ValueOf(handle), PresetScenario: thermostatdef.PresetScenarioOccupied, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(true)}}
	count, limit := uint8(1), uint8(6)
	decl := thermostatdef.Declare{
		Features: thermostatdef.FeatureHeating | thermostatdef.FeaturePresets | thermostatdef.FeatureThermostatSuggestions,
		Initial:  thermostatdef.Patch{NumberOfPresets: &count, PresetTypes: &types, Presets: &presets, MaxThermostatSuggestions: &limit},
	}
	opts := device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("thermo-tsuggest"), Name: "thermo"}
	d, err := device.NewThermostat(context.Background(), opts, decl)
	if err != nil {
		t.Fatalf("TSUGGEST without any register row: %v", err)
	}
	srv := d.Thermostat()
	if got := srv.Get(context.Background()).MaxThermostatSuggestions; got != limit {
		t.Errorf("MaxThermostatSuggestions %d, want %d", got, limit)
	}
	add := func() (any, error) {
		return srv.Underlying().MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), thermostatdef.CmdAddThermostatSuggestion,
			thermostatdef.AddThermostatSuggestionRequest{PresetHandle: handle, EffectiveTime: spec.Nullable[uint32]{Null: true}, ExpirationInMinutes: 30})
	}
	resp, err := add()
	if err != nil {
		t.Fatal(err)
	}
	st := srv.Get(context.Background())
	if r, ok := resp.(thermostatdef.AddThermostatSuggestionResponse); !ok || st.CurrentThermostatSuggestion == nil || st.CurrentThermostatSuggestion.UniqueId != r.UniqueId {
		t.Errorf("response %+v, current %+v", resp, st.CurrentThermostatSuggestion)
	}
	if st.ActivePresetHandle == nil || !bytes.Equal(*st.ActivePresetHandle, handle) {
		t.Errorf("ActivePresetHandle %q, want %q", st.ActivePresetHandle, handle)
	}
}
