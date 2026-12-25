// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

// TestParityMatterJS_LocalTemperatureNotExposed: with LTNE the
// LocalTemperature attribute stays null whatever the host reports and no
// LocalTemperatureChange is emitted — matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:930-938,
// :990-993 at effbe2151.
func TestParityMatterJS_LocalTemperatureNotExposed(t *testing.T) {
	t.Parallel()
	srv, rec := tevtServer(t, featHeatTEVT|tdef.FeatureLocalTemperatureNotExposed)
	v := int16(2150)
	srv.SetLocalTemperature(context.Background(), &v)
	if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperature); !ok || got != nil {
		t.Fatalf("LocalTemperature %v, %v under LTNE; want null", got, ok)
	}
	if got := rec.take(); len(got) != 0 {
		t.Fatalf("events %+v under LTNE, want none", got)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrLocalTemperature: int16(2200)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperature); got != nil {
		t.Fatalf("LocalTemperature %v after the host's set under LTNE; want null", got)
	}
}

// TestParityMatterJS_SetpointRaiseLowerDoesNotWrap: the raise is computed
// in a wide integer and cropped to the limit, as matter.js computes it in
// numbers (setpointRaiseLower, ThermostatServer.ts:418, :440-442;
// #clampSetpointToLimits, ThermostatServer.ts:1311-1321, both at effbe2151);
// an int16 sum would wrap and land on the minimum.
func TestParityMatterJS_SetpointRaiseLowerDoesNotWrap(t *testing.T) {
	t.Parallel()
	srv, _ := tevtServer(t, featHeatTEVT, func(c *thermo.ThermostatConfig) {
		c.AbsMaxHeatSetpointLimit = 32700
		c.InitialHeatingSetpoint = 32000
	})
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.CmdSetpointRaiseLower,
		tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 127}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint); v != int16(32700) {
		t.Fatalf("OccupiedHeatingSetpoint %v after +12.7 °C from 320.00 °C, want the 327.00 °C limit", v)
	}
}
