// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"testing"

	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestSetIsOneCommit: one host SetAttributes that changes several
// attributes of a thermo server is one commit — the change listeners hear
// one Change.
func TestSetIsOneCommit(t *testing.T) {
	t.Parallel()
	t.Run("Thermostat presets and a setpoint", func(t *testing.T) {
		t.Parallel()
		srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2000, 2600)}))
		paritytest.SetIsOneCommit(t, "*thermo.ThermostatServer", srv, map[datatype.AttributeID]any{
			tdef.AttrPresets:                 []tdef.PresetStruct{setpointPreset(1, 2100, 2600)},
			tdef.AttrOccupiedHeatingSetpoint: int16(1900),
		})
	})
	t.Run("Thermostat active preset and the system mode", func(t *testing.T) {
		t.Parallel()
		srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2100, 2700)}))
		paritytest.SetIsOneCommit(t, "*thermo.ThermostatServer", srv, map[datatype.AttributeID]any{
			tdef.AttrActivePresetHandle: []byte{1},
			tdef.AttrSystemMode:         uint8(tdef.SystemModeHeat),
		})
	})
	t.Run("ThermostatUserInterfaceConfiguration", func(t *testing.T) {
		t.Parallel()
		srv, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		paritytest.SetIsOneCommit(t, "*thermo.ThermostatUIServer", srv, map[datatype.AttributeID]any{
			tsuic.AttrTemperatureDisplayMode: uint8(1),
			tsuic.AttrKeypadLockout:          uint8(1),
		})
	})
	t.Run("TemperatureControl", func(t *testing.T) {
		t.Parallel()
		paritytest.SetIsOneCommit(t, "*thermo.TemperatureControlServer", newTC(t, numberConfig(&setter{})), map[datatype.AttributeID]any{
			tc.AttrTemperatureSetpoint: int16(-1500),
		})
	})
}
