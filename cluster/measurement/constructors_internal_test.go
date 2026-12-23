// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// TestElectricalSensorMaterialiser: a readings source mounts
// ElectricalPowerMeasurement, PowerTopology and — with a counter —
// ElectricalEnergyMeasurement; any other source mounts nothing.
func TestElectricalSensorMaterialiser(t *testing.T) {
	t.Parallel()
	servers := electricalSensorServers(specReadings{stubFloatSrc(1)}, contract.MeasurementContext{})
	if len(servers) != 3 {
		t.Fatalf("servers = %d, want power, topology and energy", len(servers))
	}
	if got := electricalSensorServers(stubFloatSrc(1), contract.MeasurementContext{}); got != nil {
		t.Errorf("a source without readings mounted %d servers", len(got))
	}
	e := energyOf{r: specReadings{stubFloatSrc(1)}}
	if v, ok := e.MatterFloatValue(context.Background()); !ok || v != 10 {
		t.Errorf("energyOf value = %v, %v; want the counter 10", v, ok)
	}
	if e.MatterMeasurementClass() != contract.MeasurementElectrical {
		t.Error("energyOf class is not Electrical")
	}
	e.OnMatterValueChanged(func(context.Context) {})()
}

// TestPowerTopologyServesTheNodeSurface: the NODE topology answers its
// globals only, refuses writes and has no commands.
func TestPowerTopologyServesTheNodeSurface(t *testing.T) {
	t.Parallel()
	s, err := NewPowerTopology(PowerTopologyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, ok := s.MatterRead(ctx, spec.AttrFeatureMap); !ok {
		t.Error("FeatureMap not served")
	}
	if _, ok := s.MatterRead(ctx, 0x0000); ok {
		t.Error("an attribute outside NODE answered")
	}
	// AvailableEndpoints (0x0000) is SET-only: not served under NODE.
	if _, err := s.MatterWrite(ctx, 0x0000, []uint16{1}); specserver.StatusOf(err) != contract.StatusUnsupportedAttribute {
		t.Errorf("write status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedAttribute)
	}
	if _, err := s.MatterInvoke(ctx, 0x00, nil); !errors.Is(err, errNoCommands) {
		t.Errorf("invoke err = %v, want errNoCommands", err)
	}
	if d := s.MatterDescribe(); d.ID != ptdef.ClusterID || d.Reportable != nil {
		t.Errorf("description = %v / %v", d.ID, d.Reportable)
	}
}

// TestConstructorsRefuseAMissingInput: PowerSource without a Supply and
// SoilMeasurement without a Source are refused; each supply variant is a
// PowerSupply.
func TestConstructorsRefuseAMissingInput(t *testing.T) {
	t.Parallel()
	if _, err := NewPowerSource(PowerSourceConfig{}); !errors.Is(err, ErrNoSupply) {
		t.Errorf("PowerSource err = %v, want ErrNoSupply", err)
	}
	if _, err := NewSoilMeasurement(SoilMeasurementConfig{}); !errors.Is(err, ErrNoSource) {
		t.Errorf("SoilMeasurement err = %v, want ErrNoSource", err)
	}
	for name, build := range map[string]func() error{
		"Temperature":        func() error { _, err := NewTemperature(TemperatureConfig{}); return err },
		"Humidity":           func() error { _, err := NewHumidity(HumidityConfig{}); return err },
		"Illuminance":        func() error { _, err := NewIlluminance(IlluminanceConfig{}); return err },
		"Pressure":           func() error { _, err := NewPressure(PressureConfig{}); return err },
		"Flow":               func() error { _, err := NewFlow(FlowConfig{}); return err },
		"ElectricalPower":    func() error { _, err := NewElectricalPower(ElectricalPowerConfig{}); return err },
		"ElectricalEnergy":   func() error { _, err := NewElectricalEnergy(ElectricalEnergyConfig{}); return err },
		"AirQuality":         func() error { _, err := NewAirQuality(AirQualityConfig{}); return err },
		"CO2Concentration":   func() error { _, err := NewCO2Concentration(ConcentrationConfig{}); return err },
		"BatteryChargeLevel": func() error { _, err := NewPowerSource(PowerSourceConfig{Supply: BatteryChargeLevel{}}); return err },
		"BatteryPercentRemaining": func() error {
			_, err := NewPowerSource(PowerSourceConfig{Supply: BatteryPercentRemaining{}})
			return err
		},
	} {
		if err := build(); !errors.Is(err, ErrNoSource) {
			t.Errorf("%s err = %v, want ErrNoSource", name, err)
		}
	}
}
