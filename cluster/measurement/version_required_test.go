// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/internal/versiondef"
)

// TestConfigWithoutAVersionIsRefused: a constructor whose configuration names
// no Matter version says so, by the configuration's name, before anything else.
func TestConfigWithoutAVersionIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		build  func() error
	}{
		"NewHeldBooleanState": {"measurement.HeldBooleanStateConfig", func() error {
			_, err := measurement.NewHeldBooleanState(measurement.HeldBooleanStateConfig{})
			return err
		}},
		"NewCOConcentration":  {"measurement.ConcentrationConfig", func() error { _, err := measurement.NewCOConcentration(measurement.ConcentrationConfig{}); return err }},
		"NewNO2Concentration": {"measurement.ConcentrationConfig", func() error { _, err := measurement.NewNO2Concentration(measurement.ConcentrationConfig{}); return err }},
		"NewOzoneConcentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewOzoneConcentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewFormaldehydeConcentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewFormaldehydeConcentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewPM1Concentration": {"measurement.ConcentrationConfig", func() error { _, err := measurement.NewPM1Concentration(measurement.ConcentrationConfig{}); return err }},
		"NewTVOCConcentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewTVOCConcentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewRadonConcentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewRadonConcentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewFlow": {"measurement.FlowConfig", func() error { _, err := measurement.NewFlow(measurement.FlowConfig{}); return err }},
		"NewElectricalPower": {"measurement.ElectricalPowerConfig", func() error {
			_, err := measurement.NewElectricalPower(measurement.ElectricalPowerConfig{})
			return err
		}},
		"NewElectricalEnergy": {"measurement.ElectricalEnergyConfig", func() error {
			_, err := measurement.NewElectricalEnergy(measurement.ElectricalEnergyConfig{})
			return err
		}},
		"NewAirQuality":       {"measurement.AirQualityConfig", func() error { _, err := measurement.NewAirQuality(measurement.AirQualityConfig{}); return err }},
		"NewCO2Concentration": {"measurement.ConcentrationConfig", func() error { _, err := measurement.NewCO2Concentration(measurement.ConcentrationConfig{}); return err }},
		"NewPM25Concentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewPM25Concentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewPM10Concentration": {"measurement.ConcentrationConfig", func() error {
			_, err := measurement.NewPM10Concentration(measurement.ConcentrationConfig{})
			return err
		}},
		"NewPowerSource":   {"measurement.PowerSourceConfig", func() error { _, err := measurement.NewPowerSource(measurement.PowerSourceConfig{}); return err }},
		"NewPowerTopology": {"measurement.PowerTopologyConfig", func() error { _, err := measurement.NewPowerTopology(measurement.PowerTopologyConfig{}); return err }},
		"NewTemperature":   {"measurement.TemperatureConfig", func() error { _, err := measurement.NewTemperature(measurement.TemperatureConfig{}); return err }},
		"NewHumidity":      {"measurement.HumidityConfig", func() error { _, err := measurement.NewHumidity(measurement.HumidityConfig{}); return err }},
		"NewIlluminance":   {"measurement.IlluminanceConfig", func() error { _, err := measurement.NewIlluminance(measurement.IlluminanceConfig{}); return err }},
		"NewPressure":      {"measurement.PressureConfig", func() error { _, err := measurement.NewPressure(measurement.PressureConfig{}); return err }},
		"NewSoilMeasurement": {"measurement.SoilMeasurementConfig", func() error {
			_, err := measurement.NewSoilMeasurement(measurement.SoilMeasurementConfig{})
			return err
		}},
	} {
		if err := tc.build(); !errors.Is(err, versiondef.ErrNoVersion) || !strings.Contains(err.Error(), tc.config) {
			t.Errorf("%s: %v, want %v for %s", name, err, versiondef.ErrNoVersion, tc.config)
		}
	}
}
