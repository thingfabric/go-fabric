// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Tests for the global attributes (FeatureMap 0xFFFC, ClusterRevision 0xFFFD),
// the OccupancySensing server, further Pressure and BooleanState cases, the
// illuminance conversion at its edges, the concentration server's described
// attributes and PowerSourceServer without an observed value.

package measurement_test

import (
	"context"
	"testing"

	booldef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/measurement"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Global attribute IDs (spec.AttrFeatureMap, spec.AttrClusterRevision).
const (
	attrGlobalFeatureMap      datatype.AttributeID = 0xFFFC
	attrGlobalClusterRevision datatype.AttributeID = 0xFFFD
)

// ── TemperatureServer global attributes ────────────────────────────────────────

func TestTemperatureServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 22, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: want ok=true")
	}
	if v == nil {
		t.Fatal("FeatureMap: want non-nil value")
	}
}

func TestTemperatureServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 22, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: want ok=true")
	}
	if v == nil {
		t.Fatal("ClusterRevision: want non-nil value")
	}
}

// ── HumidityServer global attributes + min/max/tolerance ──────────────────────

func TestHumidityServer_MatterRead_MinMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewHumidity(measurement.HumidityConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 50, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // attrMinMeasuredValue
	if !ok || v == nil {
		t.Fatalf("MinMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestHumidityServer_MatterRead_MaxMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewHumidity(measurement.HumidityConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 50, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002) // attrMaxMeasuredValue
	if !ok || v == nil {
		t.Fatalf("MaxMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestHumidityServer_MatterRead_Tolerance(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewHumidity(measurement.HumidityConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 50, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // attrTolerance
	if !ok || v == nil {
		t.Fatalf("Tolerance: got (%v, %v)", v, ok)
	}
}

func TestHumidityServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewHumidity(measurement.HumidityConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 50, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok || v == nil {
		t.Fatalf("FeatureMap: got (%v, %v)", v, ok)
	}
}

func TestHumidityServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewHumidity(measurement.HumidityConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 50, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok || v == nil {
		t.Fatalf("ClusterRevision: got (%v, %v)", v, ok)
	}
}

// ── IlluminanceServer global attributes ─────────────────────────────────────

func TestIlluminanceServer_MatterRead_MinMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok || v == nil {
		t.Fatalf("MinMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestIlluminanceServer_MatterRead_MaxMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok || v == nil {
		t.Fatalf("MaxMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestIlluminanceServer_MatterRead_Tolerance(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // attrTolerance
	if !ok || v == nil {
		t.Fatalf("Tolerance: got (%v, %v)", v, ok)
	}
}

func TestIlluminanceServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok || v == nil {
		t.Fatalf("FeatureMap: got (%v, %v)", v, ok)
	}
}

func TestIlluminanceServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok || v == nil {
		t.Fatalf("ClusterRevision: got (%v, %v)", v, ok)
	}
}

// ── Illuminance: near-zero lux ────────────────────────────────────────────────
// The logarithm of a very small positive lux value is negative; MatterRead
// must not panic on it.
func TestIlluminanceServer_MatterRead_NearZeroLux(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewIlluminance(measurement.IlluminanceConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 0.0001, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("near-zero lux: want ok=true")
	}
	_ = v // just verify no panic
}

// ── PressureServer global attributes ─────────────────────────────────────────

func TestPressureServer_MatterRead_MinMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok || v == nil {
		t.Fatalf("MinMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestPressureServer_MatterRead_MaxMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok || v == nil {
		t.Fatalf("MaxMeasuredValue: got (%v, %v)", v, ok)
	}
}

func TestPressureServer_MatterRead_Tolerance(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // attrTolerance
	if !ok || v == nil {
		t.Fatalf("Tolerance: got (%v, %v)", v, ok)
	}
}

func TestPressureServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok || v == nil {
		t.Fatalf("FeatureMap: got (%v, %v)", v, ok)
	}
}

func TestPressureServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok || v == nil {
		t.Fatalf("ClusterRevision: got (%v, %v)", v, ok)
	}
}

func TestPressureServer_MatterRead_Unknown(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1013.25, obs: true}}))
	_, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x9999)
	if ok {
		t.Fatal("unknown attr: want ok=false")
	}
}

// TestPressureServer_MatterRead_Unobserved verifies that an unobserved source
// returns (nil, true) from MatterRead for the measured value attribute.
func TestPressureServer_MatterRead_Unobserved(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 0, obs: false}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000) // attrMeasuredValue
	if !ok || v != nil {
		t.Fatalf("unobserved: want (nil, true), got (%v, %v)", v, ok)
	}
}

// A pressure far above the int16 range.
func TestPressureServer_MatterRead_VeryHighPressure(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 400000, obs: true}})) // way above int16 max
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("very high pressure: want ok=true")
	}
	_ = v
}

func TestPressureServer_MatterRead_VeryLowPressure(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPressure(measurement.PressureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: -400000, obs: true}})) // way below int16 min
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("very low pressure: want ok=true")
	}
	_ = v
}

// ── BooleanState global attributes ────────────────────────────────────

func TestBooleanStateServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedBooleanState(versiontest.Profile(), fakeBool{class: contract.MeasurementContact, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok || v == nil {
		t.Fatalf("FeatureMap: got (%v, %v)", v, ok)
	}
}

// The StateChange event the bridge emits is listed: CHGEVENT, which the
// server advertises, makes it mandatory ("CHGEVENT, O").
func TestBooleanStateServer_MatterEvents(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedBooleanState(versiontest.Profile(), fakeBool{class: contract.MeasurementContact, val: true, obs: true}))
	if got := s.MatterDescribe().Events; len(got) != 1 || got[0] != booldef.EventStateChange {
		t.Fatalf("description Events = %v, want [StateChange]", got)
	}
}

func TestBooleanStateServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedBooleanState(versiontest.Profile(), fakeBool{class: contract.MeasurementContact, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok || v == nil {
		t.Fatalf("ClusterRevision: got (%v, %v)", v, ok)
	}
}

func TestBooleanStateServer_MatterRead_Unknown(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedBooleanState(versiontest.Profile(), fakeBool{class: contract.MeasurementContact, val: true, obs: true}))
	_, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x9999)
	if ok {
		t.Fatal("unknown attr: want ok=false")
	}
}

// ── OccupancySensing ──────────────────────────────────────────────────

func TestOccupancySensingServer_MatterRead_Unobserved(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: false, obs: false}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000) // attrOccupancy, not nullable
	if !ok || v != uint8(0) {
		t.Fatalf("unobserved: want (0, true), got (%v, %v)", v, ok)
	}
}

func TestOccupancySensingServer_MatterRead_OccupancySensorType(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // attrOccupancySensorType
	if !ok || v == nil {
		t.Fatalf("OccupancySensorType: got (%v, %v)", v, ok)
	}
}

func TestOccupancySensingServer_MatterRead_OccupancySensorBmp(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002) // attrOccupancySensorBmp
	if !ok || v == nil {
		t.Fatalf("OccupancySensorBmp: got (%v, %v)", v, ok)
	}
}

func TestOccupancySensingServer_MatterRead_ClusterRevision(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalClusterRevision)
	if !ok || v == nil {
		t.Fatalf("ClusterRevision: got (%v, %v)", v, ok)
	}
}

func TestOccupancySensingServer_MatterWrite_ReadOnly(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, nil); err == nil {
		t.Error("MatterWrite: want non-nil error")
	}
}

func TestOccupancySensingServer_MatterInvoke_Rejected(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	_, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("MatterInvoke: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

func TestOccupancySensingServer_MatterReportable_NonEmpty(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	if len(s.MatterDescribe().Reportable) == 0 {
		t.Error("description Reportable: want non-empty")
	}
}

func TestOccupancySensingServer_MatterAttributes_NonEmpty(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	if len(s.MatterDescribe().Attributes) == 0 {
		t.Error("description Attributes: want non-empty")
	}
}

// ── concentrationServer the description's Attributes ─────────────────────────────────────

func TestCO2ConcentrationServer_MatterAttributes_NonEmpty(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewCO2Concentration(measurement.ConcentrationConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 400, obs: true}}))
	if len(s.MatterDescribe().Attributes) == 0 {
		t.Error("CO2ConcentrationServer.description Attributes: want non-empty")
	}
}

func TestPM25ConcentrationServer_MatterAttributes_NonEmpty(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPM25Concentration(measurement.ConcentrationConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 10, obs: true}}))
	if len(s.MatterDescribe().Attributes) == 0 {
		t.Error("PM25ConcentrationServer.description Attributes: want non-empty")
	}
}

// ── PowerSourceServer unobserved ──────────────────────────────────────────────

// TestPowerSourceServer_MatterRead_BatReplacementNeeded_Unobserved verifies
// the attrPwrBatReplacementNeeded path when the source has not been observed:
// the returned value is false (default safe state) with ok=true.
func TestPowerSourceServer_MatterRead_BatReplacementNeeded_Unobserved(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewPowerSource(measurement.PowerSourceConfig{Version: versiontest.Profile(), Supply: measurement.BatteryChargeLevel{Source: fakeBool{class: contract.MeasurementBattery, val: false, obs: false}}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x000F) // attrPwrBatReplacementNeeded
	if !ok {
		t.Fatal("BatReplacementNeeded unobserved: want ok=true")
	}
	// The source answers (false, false) when unobserved, and the server
	// reports a low battery only for an observed one: the value is false.
	if b, isBool := v.(bool); !isBool || b {
		t.Fatalf("BatReplacementNeeded unobserved = %v, want false", v)
	}
}

// ── OccupancySensing: FeatureMap attribute ──────────────────────────────

// TestOccupancySensingServer_MatterRead_FeatureMap pins the advertised
// sensor-type feature to PIR. matter.js
// packages/model/src/standard/elements/occupancy-sensing.element.ts gives
// OTHER constraint "0" and PIR constraint "1", so PIR is bit 1 (0x02).
// Bit 0 advertises OTHER, which contradicts OccupancySensorType (0x0001)
// and OccupancySensorTypeBitmap (0x0002) — both of which report PIR.
func TestOccupancySensingServer_MatterRead_FeatureMap(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.SourcedOccupancy(versiontest.Profile(), fakeBool{class: contract.MeasurementOccupancy, val: true, obs: true}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrGlobalFeatureMap)
	if !ok || v == nil {
		t.Fatalf("OccupancySensing FeatureMap: got (%v, %v)", v, ok)
	}
	fm, isU32 := v.(uint32)
	if !isU32 {
		t.Fatalf("OccupancySensing FeatureMap is %T, want uint32", v)
	}
	const (
		featureOther = uint32(1 << 0)
		featurePIR   = uint32(1 << 1)
	)
	if fm&featurePIR == 0 {
		t.Errorf("FeatureMap = 0x%02X: PIR bit (0x02) not set", fm)
	}
	if fm&featureOther != 0 {
		t.Errorf("FeatureMap = 0x%02X: OTHER bit (0x01) set, but the sensor-type attributes report PIR", fm)
	}
}

// ── ElectricalPowerServer: NumberOfMeasurementTypes attribute ─────────────────

func TestElectricalPowerServer_MatterRead_NumberOfMeasurementTypes(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewElectricalPower(measurement.ElectricalPowerConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1500, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // attrElPwrNumberOfMeasurementTypes
	if !ok || v == nil {
		t.Fatalf("NumberOfMeasurementTypes: got (%v, %v)", v, ok)
	}
}

// ── ElectricalPowerServer global attributes ─────────────────────────────────

func TestElectricalPowerServer_MatterRead_Unknown(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewElectricalPower(measurement.ElectricalPowerConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1500, obs: true}}))
	_, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x9999)
	if ok {
		t.Fatal("unknown attr: want ok=false")
	}
}

func TestElectricalEnergyServer_MatterRead_Unknown(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewElectricalEnergy(measurement.ElectricalEnergyConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 100, obs: true}}))
	_, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x9999)
	if ok {
		t.Fatal("unknown attr: want ok=false")
	}
}

// TestElectricalPowerAccuracyPerServedType pins that Accuracy
// has one entry per measurement type the server serves — Voltage,
// ActiveCurrent, ActivePower and Frequency, each within its attribute's
// constraint — and NumberOfMeasurementTypes is their count, as the
// cluster's model text asks (ActivePower's entry and one for each further
// type served).
func TestElectricalPowerAccuracyPerServedType(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewElectricalPower(measurement.ElectricalPowerConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 1500, obs: true}}))
	v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), epmdef.AttrAccuracy)
	list, ok := v.([]epmdef.MeasurementAccuracyStruct)
	if !ok {
		t.Fatalf("Accuracy = %T", v)
	}
	want := []struct {
		typ      epmdef.MeasurementTypeEnum
		min, max int64
	}{
		{epmdef.MeasurementTypeVoltage, -(1 << 62), 1 << 62},
		{epmdef.MeasurementTypeActiveCurrent, -(1 << 62), 1 << 62},
		{epmdef.MeasurementTypeActivePower, -(1 << 62), 1 << 62},
		{epmdef.MeasurementTypeFrequency, 0, 1_000_000},
	}
	if len(list) != len(want) {
		t.Fatalf("Accuracy has %d entries, want %d", len(list), len(want))
	}
	for i, w := range want {
		e := list[i]
		if e.MeasurementType != w.typ || e.MinMeasuredValue != w.min || e.MaxMeasuredValue != w.max ||
			len(e.AccuracyRanges) != 1 || e.AccuracyRanges[0].RangeMin != w.min || e.AccuracyRanges[0].RangeMax != w.max {
			t.Errorf("Accuracy[%d] = %+v, want type %d over %d..%d", i, e, w.typ, w.min, w.max)
		}
	}
	if n, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), epmdef.AttrNumberOfMeasurementTypes); n != uint8(len(list)) {
		t.Errorf("NumberOfMeasurementTypes = %v, want %d", n, len(list))
	}
}
