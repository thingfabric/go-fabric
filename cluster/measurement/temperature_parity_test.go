// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// Package measurement — TemperatureMeasurement cluster-server parity
// tests against matter.js at 2fc8945be.
//
// matter.js states the cluster in
// packages/model/src/standard/elements/temperature-measurement.element.ts;
// its TemperatureMeasurementServer
// (packages/node/src/behaviors/temperature-measurement/TemperatureMeasurementServer.ts)
// adds no behaviour and has no test of its own. The cases below follow the
// element definition and connectedhomeip
// src/app/clusters/temperature-measurement-server/; each names the source
// of what it holds.

package measurement_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/datatype"
)

// All tests use fakeFloat from measurement_test.go (same package, visible
// without redeclaration).

// TestParityMatterJS_TempServer_ClusterID locks the cluster ID 0x0402.
//
// Mirrors matter.js packages/model/src/standard/elements/
// temperature-measurement.element.ts:13 at 2fc8945be (id: 0x0402, classification
// "application").
func TestParityMatterJS_TempServer_ClusterID(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	const wantID datatype.ClusterID = 0x0402
	if got := s.MatterDescribe().ID; got != wantID {
		t.Errorf("ClusterID = 0x%04X, want 0x%04X", got, wantID)
	}
}

// TestParityMatterJS_TempServer_Revision6 pins the cluster revision at 6.
//
// Mirrors matter.js packages/model/src/standard/elements/
// temperature-measurement.element.ts:14 (ClusterRevision default: 6).
func TestParityMatterJS_TempServer_Revision6(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD) // ClusterRevision
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if got := v.(uint16); got != 6 {
		t.Errorf("ClusterRevision = %d, want 6 (matter.js HEAD)", got)
	}
}

// TestParityMatterJS_TempServer_MeasuredValueEncoding verifies the
// Celsius → int16 (×0.01 °C) wire encoding. 21.5 °C → 2150.
//
// Mirrors matter.js packages/model/src/standard/elements/
// temperature-measurement.element.ts:15-26 at 2fc8945be (MeasuredValue type
// temperature, between MinMeasuredValue, at least -27315, and
// MaxMeasuredValue) and chip
// src/app/clusters/temperature-measurement-server/
// TemperatureMeasurementCluster.cpp:28 at 043d5633
// (kMaxMeasuredValueRange, 32766).
func TestParityMatterJS_TempServer_MeasuredValueEncoding(t *testing.T) {
	t.Parallel()
	cases := []struct {
		celsius float64
		want    int16
	}{
		{0.0, 0},
		{21.5, 2150},
		{-10.0, -1000},
		{100.0, 10000},
	}
	for _, tc := range cases {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: tc.celsius, obs: true}}))
			v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
			if !ok {
				t.Fatal("MeasuredValue: ok=false")
			}
			if got := v.(int16); got != tc.want {
				t.Errorf("%.1f °C → wire %d, want %d", tc.celsius, got, tc.want)
			}
		})
	}
}

// TestParityMatterJS_TempServer_NullOnUnavailable verifies that (nil, true)
// is returned when the source has no observed value: MeasuredValue is
// nullable, and null is also what matter.js serves for a nullable member
// without a value (SelectDefaultValue.ts:163-166).
//
// Mirrors matter.js MeasuredValue (quality "X"),
// packages/model/src/standard/elements/temperature-measurement.element.ts:15-18.
func TestParityMatterJS_TempServer_NullOnUnavailable(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 0, obs: false}})) // obs=false → unavailable
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MeasuredValue unavailable: ok=false, want true (null-capable attribute)")
	}
	if v != nil {
		t.Errorf("MeasuredValue unavailable: got %v, want nil", v)
	}
}

// TestParityMatterJS_TempServer_SaturationHighAtSpecCeiling verifies that
// extreme temperatures clamp at 32766, the served MaxMeasuredValue.
//
// connectedhomeip bounds MinMeasuredValue by the same number:
// kMaxMeasuredValueRange, src/app/clusters/temperature-measurement-server/TemperatureMeasurementCluster.cpp:27-28.
func TestParityMatterJS_TempServer_SaturationHighAtSpecCeiling(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 5000.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("ok=false for saturated high")
	}
	const wantMax int16 = 32766
	if got := v.(int16); got != wantMax {
		t.Errorf("saturation high = %d, want %d", got, wantMax)
	}
}

// TestParityMatterJS_TempServer_SaturationLowAtAbsoluteZero verifies that
// below-absolute-zero temperatures clamp at -27315 (−273.15 °C).
//
// Mirrors chip src/app/clusters/temperature-measurement-server/
// TemperatureMeasurementCluster.cpp:26 kMinMeasuredValueRange=-27315.
func TestParityMatterJS_TempServer_SaturationLowAtAbsoluteZero(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: -500.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("ok=false for saturated low")
	}
	const wantMin int16 = -27315
	if got := v.(int16); got != wantMin {
		t.Errorf("saturation low = %d, want %d (absolute zero floor)", got, wantMin)
	}
}

// TestParityMatterJS_TempServer_MinMeasuredValue verifies the static
// MinMeasuredValue attribute (-27315 = -273.15 °C).
//
// Mirrors matter.js temperature-measurement.element.ts MinMeasuredValue
// constraint "-27315 to 32766" (temperature-measurement.element.ts:19-22).
func TestParityMatterJS_TempServer_MinMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("MinMeasuredValue: ok=false")
	}
	if got := v.(int16); got != -27315 {
		t.Errorf("MinMeasuredValue = %d, want -27315", got)
	}
}

// TestParityMatterJS_TempServer_MaxMeasuredValue verifies the static
// MaxMeasuredValue attribute, 32766.
//
// matter.js bounds it from below only: MaxMeasuredValue, constraint
// "min minMeasuredValue + 1" (temperature-measurement.element.ts:23-26).
func TestParityMatterJS_TempServer_MaxMeasuredValue(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("MaxMeasuredValue: ok=false")
	}
	if got := v.(int16); got != 32766 {
		t.Errorf("MaxMeasuredValue = %d, want 32766", got)
	}
}

// TestParityMatterJS_TempServer_WriteAlwaysErrors verifies that
// TemperatureMeasurement is a read-only cluster — write must return an error.
//
// Mirrors matter.js temperature-measurement.element.ts — all attributes
// are R (read) with no W (write) access.
func TestParityMatterJS_TempServer_WriteAlwaysErrors(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, int16(2000)); err == nil {
		t.Error("MatterWrite on read-only cluster: expected error, got nil")
	}
}

// TestParityMatterJS_TempServer_InvokeAlwaysErrors verifies that
// TemperatureMeasurement has no commands.
//
// Mirrors matter.js temperature-measurement.element.ts — no commands
// defined (accepted command list empty).
func TestParityMatterJS_TempServer_InvokeAlwaysErrors(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	if _, err := s.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, nil); err == nil {
		t.Error("MatterInvoke on cluster with no commands: expected error, got nil")
	}
}

// TestParityMatterJS_TempServer_Tolerance verifies the Tolerance attribute
// (0x0003) returns uint16(0) — go-fabric has no sensor-specific
// tolerance data, so we advertise 0 (exactly correct).
//
// Mirrors matter.js temperature-measurement.element.ts Tolerance type
// uint16 (default 0).
func TestParityMatterJS_TempServer_Tolerance(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 20.0, obs: true}}))
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("Tolerance: ok=false")
	}
	if got := v.(uint16); got != 0 {
		t.Errorf("Tolerance = %d, want 0", got)
	}
}

// TestParityMatterJS_TempServer_NullableInt16_WireContract pins the wire
// contract for the nullable int16 MeasuredValue attribute. When the source
// reports no value (obs=false), MatterRead returns (nil, true), which the
// dispatcher encodes as a TLV null (anonymous tag, control byte 0x14), NOT
// as a missing attribute (ok=false, answered UnsupportedAttribute) and NOT
// as an int16 payload. matter.js writes the same null
// (encodeTlvInternal, TlvNullable.ts:74-80).
//
// This test holds (nil, true) at the cluster layer; the byte is held by
// TestCodecParity_NullableString_Null and TestCodecParity_AnyNull in
// tlv/codec_parity_test.go.
//
// Source: MeasuredValue, type temperature, quality "X",
// packages/model/src/standard/elements/temperature-measurement.element.ts:15-18
// at 2fc8945be.
func TestParityMatterJS_TempServer_NullableInt16_WireContract(t *testing.T) {
	t.Parallel()
	s := mustServer(measurement.NewTemperature(measurement.TemperatureConfig{Version: versiontest.Profile(), Source: fakeFloat{val: 0, obs: false}}))

	// Contract part 1: (nil, true) must be returned — not (nil, false).
	v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MeasuredValue unavailable: ok=false — nullable attribute must return (nil, true), not (nil, false); dispatcher encodes ok=false as UnsupportedAttribute which is incorrect for a null-capable attribute")
	}
	if v != nil {
		t.Errorf("MeasuredValue unavailable: got %v (%T), want nil — must signal null to dispatcher", v, v)
	}

	// Contract part 2: the value must NOT be type-assertable to int16 — it
	// is nil, not a zero int16, which would be a valid temperature (0.00 °C).
	if _, isInt16 := v.(int16); isInt16 {
		t.Error("MeasuredValue unavailable returns int16(0) instead of nil — would hide sensor unavailability as 0 °C on the wire")
	}
}
