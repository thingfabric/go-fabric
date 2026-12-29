// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package measurement

import (
	"context"
	"errors"
	"math"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	soildef "thingfabric.dev/go-fabric/cluster/spec/soilmeasurement"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// soilStub is a SoilMoistureSource whose reading the test moves.
type soilStub struct {
	value    float64
	observed bool
	limits   soildef.MeasurementAccuracyStruct
}

func (s *soilStub) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementSoilMoisture
}

func (s *soilStub) MatterFloatValue(_ context.Context) (float64, bool) { return s.value, s.observed }

func (s *soilStub) MatterSoilMoistureLimits() soildef.MeasurementAccuracyStruct {
	return s.limits
}

// demoSoilLimits are the all-clusters app's limits
// (soil-measurement-stub.cpp:30-41), narrowed to 10..90 so a reading can fall
// outside them on both sides.
func demoSoilLimits() soildef.MeasurementAccuracyStruct {
	pm := uint16(10)
	return soildef.MeasurementAccuracyStruct{
		MeasurementType:  soildef.MeasurementTypeSoilMoisture,
		Measured:         true,
		MinMeasuredValue: 10,
		MaxMeasuredValue: 90,
		AccuracyRanges:   []soildef.MeasurementAccuracyRangeStruct{{RangeMin: 10, RangeMax: 90, PercentMax: &pm}},
	}
}

func TestSoilMeasurementReadsLimitsAsGiven(t *testing.T) {
	t.Parallel()
	src := &soilStub{limits: demoSoilLimits()}
	srv := mustServer(NewSoilMeasurement(SoilMeasurementConfig{Version: versiontest.Profile(), Source: src}))
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), soildef.AttrSoilMoistureMeasurementLimits)
	got, isStruct := v.(soildef.MeasurementAccuracyStruct)
	if !ok || !isStruct || got.MinMeasuredValue != 10 || got.MaxMeasuredValue != 90 || len(got.AccuracyRanges) != 1 {
		t.Fatalf("limits = %#v (%v)", v, ok)
	}
	// The value encodes and decodes through the generated attribute codec.
	if _, err := soildef.Definition(versiontest.Profile()).Attribute(soildef.AttrSoilMoistureMeasurementLimits).Decode(spectest.Decode(t, spectest.Encode(t, got))); err != nil {
		t.Errorf("limits do not decode: %v", err)
	}
	if srv.MatterDescribe().ID != 0x0430 {
		t.Errorf("cluster id = 0x%04X", srv.MatterDescribe().ID)
	}
	if rev, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); rev != soildef.Definition(versiontest.Profile()).Revision {
		t.Errorf("ClusterRevision = %v", rev)
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002); ok {
		t.Error("an unknown attribute read succeeded")
	}
}

// TestSoilMeasurementMeasuredValueFollowsChipBounds walks the rules of
// SoilMeasurementCluster.cpp: null at start (:30), a reading inside the
// limits stored (:68), one outside refused and the previous value kept
// (:63-65), null again when the source loses its reading.
func TestSoilMeasurementMeasuredValueFollowsChipBounds(t *testing.T) {
	t.Parallel()
	src := &soilStub{limits: demoSoilLimits()}
	srv := mustServer(NewSoilMeasurement(SoilMeasurementConfig{Version: versiontest.Profile(), Source: src}))
	read := func() any {
		t.Helper()
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), soildef.AttrSoilMoistureMeasuredValue)
		if !ok {
			t.Fatal("SoilMoistureMeasuredValue unreadable")
		}
		return v
	}
	if v := read(); v != nil {
		t.Fatalf("initial value = %v, want null", v)
	}
	src.value, src.observed = 5, true // below the limits, nothing stored yet
	if v := read(); v != nil {
		t.Errorf("below-limit reading with no previous value = %v, want null", v)
	}
	src.value = 42.4
	if v := read(); v != uint8(42) {
		t.Errorf("in-limit reading = %v, want 42", v)
	}
	for _, out := range []float64{95, -3, 300, math.NaN()} {
		src.value = out
		if v := read(); v != uint8(42) {
			t.Errorf("reading %v outside the limits = %v, want the previous 42", out, v)
		}
	}
	src.value = 90
	if v := read(); v != uint8(90) {
		t.Errorf("reading at the max bound = %v, want 90", v)
	}
	src.observed = false
	if v := read(); v != nil {
		t.Errorf("unobserved reading = %v, want null", v)
	}
}

func TestSoilMeasurementIsReadOnlyAndHasNoCommands(t *testing.T) {
	t.Parallel()
	srv := mustServer(NewSoilMeasurement(SoilMeasurementConfig{Version: versiontest.Profile(), Source: &soilStub{limits: demoSoilLimits()}}))
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), soildef.AttrSoilMoistureMeasuredValue, uint8(1)); err == nil {
		t.Error("write accepted")
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, nil); !errors.Is(err, errNoCommands) {
		t.Errorf("invoke = %v, want errNoCommands", err)
	}
	if got := srv.MatterDescribe().Reportable; len(got) != 1 || got[0] != soildef.AttrSoilMoistureMeasuredValue {
		t.Errorf("reportable = %v", got)
	}
	if got := srv.MatterDescribe().Attributes; len(got) != 2 {
		t.Errorf("attributes = %v", got)
	}
}

// TestSoilMoistureMaterializes checks the registered kind: a source with
// limits mounts SoilMeasurement, a plain float source mounts nothing.
func TestSoilMoistureMaterializes(t *testing.T) {
	t.Parallel()
	m, ok := builtinMaterializers[contract.MeasurementSoilMoisture]
	if !ok {
		t.Fatal("no materialiser for MeasurementSoilMoisture")
	}
	got := m(&soilStub{limits: demoSoilLimits()}, contract.MeasurementContext{Version: versiontest.Current, EndpointID: 3})
	if len(got) != 1 || got[0].MatterDescribe().ID != soildef.ClusterID {
		t.Errorf("materialised %v", got)
	}
	if got := m(stubFloatSrc(1), contract.MeasurementContext{Version: versiontest.Current}); got != nil {
		t.Errorf("a source without limits materialised %v", got)
	}
}

// TestSoilMaterializedReadKeepsNoPreviousReading pins the materialiser's
// half of the contract the server's doc states: the materialiser builds a
// new server per call, so a reading outside the limits reads null through
// a fresh materialisation, while one kept instance answers the previous
// reading inside them. Keeping the instance is the endpoint's (endpoint
// TestSoilLastReadingSurvivesAMaterialisation); the server opts in.
func TestSoilMaterializedReadKeepsNoPreviousReading(t *testing.T) {
	t.Parallel()
	m := builtinMaterializers[contract.MeasurementSoilMoisture]
	src := &soilStub{value: 40, observed: true, limits: demoSoilLimits()}
	kept := m(src, contract.MeasurementContext{Version: versiontest.Current, EndpointID: 3})[0]
	read := func(srv contract.ClusterServer) any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), soildef.AttrSoilMoistureMeasuredValue)
		return v
	}
	if v := read(kept); v != uint8(40) {
		t.Fatalf("in limits: %v, want 40", v)
	}
	src.value = 95
	if v := read(m(src, contract.MeasurementContext{Version: versiontest.Current, EndpointID: 3})[0]); v != nil {
		t.Errorf("out of limits through a fresh materialisation: %v, want null", v)
	}
	if v := read(kept); v != uint8(40) {
		t.Errorf("out of limits through the kept instance: %v, want 40", v)
	}
	if !kept.MatterDescribe().KeepInstance {
		t.Fatal("SoilMeasurementServer does not opt into the endpoint's kept servers (ClusterDescription.KeepInstance)")
	}
	if v := read(kept); v != uint8(40) {
		t.Errorf("after MatterDescribe: %v, want 40", v)
	}
}
