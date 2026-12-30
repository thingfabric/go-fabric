// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
	tmdef "thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// thermostatModeCore are the core tags thermostatModeDevice declares.
var thermostatModeCore = []uint16{modebase.ThermostatTagHeat}

// thermostatModeDevice is a water heater at Matter 1.7 with a ThermostatMode
// on a declared ModeChanger.
func thermostatModeDevice() (*Device, error) {
	return New(context.Background(), typesAt(versiontest.Of("1.7")).byName["WaterHeater"], optionsAt("WaterHeater", "1.7"), req("WaterHeater", tmdef.Declare{
		ModeChanger: &fakeModes[tmdef.ModeChangeStatus]{},
		Features:    tmdef.FeatureCoreModes,
		Initial: tmdef.Patch{
			SupportedModes: &[]tmdef.ModeOptionStruct{
				{Label: "Off", Mode: 0, ModeTags: []tmdef.ModeTagStruct{{Value: tmdef.ModeTagOff}}},
				{Label: "Heat", Mode: 1, ModeTags: []tmdef.ModeTagStruct{{Value: tmdef.ModeTagHeat}}},
			},
			CurrentMode: new(uint8(1)), CoreModeTags: &thermostatModeCore,
		},
	})...)
}

// TestThermostatModeRunsOnItsPort: the mode server takes CurrentMode and the
// core tags from Initial.
func TestThermostatModeRunsOnItsPort(t *testing.T) {
	t.Parallel()
	d, err := thermostatModeDevice()
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Server(tmdef.ClusterID)
	if v, ok := srv.MatterRead(t.Context(), tmdef.AttrCoreModeTags); !ok || !reflect.DeepEqual(v, thermostatModeCore) {
		t.Errorf("CoreModeTags = %v, %v, want %v", v, ok, thermostatModeCore)
	}
	if v, _ := srv.MatterRead(t.Context(), tmdef.AttrCurrentMode); v != uint8(1) {
		t.Errorf("CurrentMode = %v, want 1", v)
	}
}
