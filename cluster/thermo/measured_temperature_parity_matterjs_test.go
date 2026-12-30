// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

// TestParityMatterJS_MeasuredTemperatureIsCalibrated: the measured input
// adds LocalTemperatureCalibration × 10 to a non-null value; the direct
// setter stores as given; a null measurement sets the attribute null; with
// LTNE the attribute stays null — matter.js ThermostatServer.ts:985-1001 at
// 2fc8945be: the calibration :986-988, the write unless LTNE :990-993 (the
// guard :991), a null measurement setting the attribute null :992 and
// leaving the internal value :997; the handler of the external measurement
// :971-975.
func TestParityMatterJS_MeasuredTemperatureIsCalibrated(t *testing.T) {
	t.Parallel()
	read := func(srv *thermo.ThermostatServer) any {
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperature)
		if !ok {
			t.Fatal("LocalTemperature not served")
		}
		return v
	}
	srv := mustNew(t, thermo.DefaultThermostatConfig(versiontest.Profile()))
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperatureCalibration, int8(-5)); err != nil {
		t.Fatal(err)
	}
	m := int16(2150)
	srv.SetMeasuredTemperature(context.Background(), &m)
	if got := read(srv); got != int16(2100) {
		t.Errorf("measured 2150 with calibration -5 reads %v, want 2100", got)
	}
	srv.SetLocalTemperature(context.Background(), &m)
	if got := read(srv); got != int16(2150) {
		t.Errorf("the direct setter's 2150 reads %v, want it uncalibrated", got)
	}
	srv.SetMeasuredTemperature(context.Background(), nil)
	if got := read(srv); got != nil {
		t.Errorf("a null measurement reads %v, want null", got)
	}

	ltne, _ := tevtServer(t, featHeatTEVT|tdef.FeatureLocalTemperatureNotExposed)
	ltne.SetMeasuredTemperature(context.Background(), &m)
	if got := read(ltne); got != nil {
		t.Errorf("a measurement under LTNE reads %v, want null", got)
	}
}
