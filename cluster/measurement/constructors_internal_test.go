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
	_ = s.MatterDataVersion()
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
	if _, err := NewSoilMeasurement(SoilMeasurementConfig{}); !errors.Is(err, ErrNoSoilSource) {
		t.Errorf("SoilMeasurement err = %v, want ErrNoSoilSource", err)
	}
	for _, s := range []PowerSupply{BatteryChargeLevel{}, BatteryPercentRemaining{}, WiredSupply{}} {
		s.powerSupply()
	}
}
