// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
)

// TestParityMatterJS_SystemModeDrivesRunningMode: a SystemMode that
// changes to Off, Heat or Cool sets ThermostatRunningMode to the same
// mode when the attribute is served, by a controller's write and by the
// host's SetSystemMode alike, and emits RunningModeChange; Auto leaves it
// — matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1645,
// :1653-1665 at effbe2151 (#handleSystemModeChange).
func TestParityMatterJS_SystemModeDrivesRunningMode(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, rec := tevtServer(t, featAutoTEVT)
	runningMode := func() uint8 {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrThermostatRunningMode)
		return v.(uint8)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeHeat)); err != nil {
		t.Fatal(err)
	}
	if got := runningMode(); got != uint8(tdef.ThermostatRunningModeHeat) {
		t.Fatalf("ThermostatRunningMode %d after SystemMode Heat, want Heat", got)
	}
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventSystemModeChange), uint32(tdef.EventRunningModeChange))
	if e := got[1].data.(tdef.RunningModeChangeEvent); *e.PreviousRunningMode != tdef.ThermostatRunningModeOff || e.CurrentRunningMode != tdef.ThermostatRunningModeHeat {
		t.Errorf("RunningModeChange %+v", e)
	}

	srv.SetSystemMode(context.Background(), tdef.SystemModeCool)
	if got := runningMode(); got != uint8(tdef.ThermostatRunningModeCool) {
		t.Fatalf("ThermostatRunningMode %d after SetSystemMode Cool, want Cool", got)
	}
	wantIDs(t, rec.take(), uint32(tdef.EventSystemModeChange), uint32(tdef.EventRunningModeChange))

	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeAuto)); err != nil {
		t.Fatal(err)
	}
	if got := runningMode(); got != uint8(tdef.ThermostatRunningModeCool) {
		t.Fatalf("ThermostatRunningMode %d after SystemMode Auto, want Cool kept", got)
	}
	wantIDs(t, rec.take(), uint32(tdef.EventSystemModeChange))

	srv.SetSystemMode(context.Background(), tdef.SystemModeOff)
	if got := runningMode(); got != uint8(tdef.ThermostatRunningModeOff) {
		t.Fatalf("ThermostatRunningMode %d after SetSystemMode Off, want Off", got)
	}
}
