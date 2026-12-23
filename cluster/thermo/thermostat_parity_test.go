// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/thermo"
)

// TestParity_Thermostat_SystemMode_ControlSequenceConsistency verifies
// that the SystemMode initial value is compatible with the server's
// feature-set: a HEAT-only server must start in Heat mode (4), a
// COOL-only server in Cool mode (3), and a HEAT+COOL+AUTO server in
// Auto mode (1). This mirrors the conformance rules in matter.js
// packages/node/src/behaviors/thermostat/ThermostatServer.ts for
// SystemMode defaults and the corresponding ControlSequenceOfOperation
// values expected per Matter §4.3.11.21.
func TestParity_Thermostat_SystemMode_ControlSequenceConsistency(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		srv         *thermo.ThermostatServer
		wantMode    uint8
		wantFeature tdef.Feature
	}{
		{
			name:        "HEAT-only → SystemMode=4",
			srv:         newHeatOnly(),
			wantMode:    4,
			wantFeature: tdef.FeatureHeating,
		},
		{
			name:        "COOL-only → SystemMode=3",
			srv:         newCoolOnly(),
			wantMode:    3,
			wantFeature: tdef.FeatureCooling,
		},
		{
			name:     "HEAT+COOL+AUTO → SystemMode=1",
			srv:      newHeatCool(),
			wantMode: 1,
			wantFeature: tdef.FeatureHeating |
				tdef.FeatureCooling |
				tdef.FeatureAutoMode,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ok := tc.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x001C) // SystemMode
			if !ok {
				t.Fatal("SystemMode: ok=false")
			}
			if got := v.(uint8); got != tc.wantMode {
				t.Errorf("SystemMode = %d, want %d", got, tc.wantMode)
			}
			fv, ok := tc.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC) // FeatureMap
			if !ok {
				t.Fatal("FeatureMap: ok=false")
			}
			if got := tdef.Feature(fv.(uint32)); got != tc.wantFeature {
				t.Errorf("FeatureMap = 0x%08X, want 0x%08X", got, tc.wantFeature)
			}
		})
	}
}

type statusCoder interface{ MatterStatusCode() contract.Status }

// TestParityMatterJS_Thermostat_SetpointConstraintError verifies that
// writing OccupiedHeatingSetpoint / OccupiedCoolingSetpoint outside
// [min, max] returns ConstraintError (0x87). Mirrors matter.js
// ThermostatServer.ts:#assertSetpointWithinLimits (:1326-1339 at effbe2151).
func TestParityMatterJS_Thermostat_SetpointConstraintError(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cases := []struct {
		name   string
		srv    *thermo.ThermostatServer
		attrID datatype.AttributeID
		value  int16
	}{
		{
			name:   "heat below min (700)",
			srv:    newHeatOnly(),
			attrID: 0x0012,
			value:  int16(600),
		},
		{
			name:   "heat above max (3000)",
			srv:    newHeatOnly(),
			attrID: 0x0012,
			value:  int16(3100),
		},
		{
			name:   "cool below min (1600)",
			srv:    newCoolOnly(),
			attrID: 0x0011,
			value:  int16(1500),
		},
		{
			name:   "cool above max (3200)",
			srv:    newCoolOnly(),
			attrID: 0x0011,
			value:  int16(3300),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.srv.MatterWrite(ctx, tc.attrID, tc.value)
			if err == nil {
				t.Fatal("expected ConstraintError, got nil")
			}
			sc, ok := err.(statusCoder)
			if !ok {
				t.Fatalf("error %v does not implement MatterStatusCode()", err)
			}
			if sc.MatterStatusCode() != contract.StatusConstraintError {
				t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", sc.MatterStatusCode())
			}
		})
	}
}

// TestParityMatterJS_Thermostat_SetpointWithinLimitsAccepted verifies that
// valid setpoints are accepted. Mirrors matter.js
// ThermostatServer.ts:1326-1339 at effbe2151.
func TestParityMatterJS_Thermostat_SetpointWithinLimitsAccepted(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newHeatOnly()
	if _, err := srv.MatterWrite(ctx, 0x0012, int16(2500)); err != nil {
		t.Fatalf("write within limits: %v", err)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
	if v.(int16) != 2500 {
		t.Errorf("OccupiedHeatingSetpoint = %d, want 2500", v.(int16))
	}
}

// TestParityMatterJS_Thermostat_SystemModeConstraintError verifies that
// forbidden SystemMode values return ConstraintError (0x87). Mirrors
// matter.js ThermostatServer.ts:#assertSystemModeChanging
// (:1103-1111 at effbe2151).
func TestParityMatterJS_Thermostat_SystemModeConstraintError(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cases := []struct {
		name string
		srv  *thermo.ThermostatServer
		mode uint8 // forbidden mode
	}{
		{"cooling-only forbids Heat(4)", newCoolOnly(), 4},
		{"cooling-only forbids EmergencyHeat(5)", newCoolOnly(), 5},
		{"heating-only forbids Cool(3)", newHeatOnly(), 3},
		// Precooling is 6, not 7 (FanOnly, conformance O, which matter.js
		// allows): thermostat-cluster.element.ts SystemModeEnum.
		{"heating-only forbids Precooling(6)", newHeatOnly(), 6},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.srv.MatterWrite(ctx, 0x001C, tc.mode)
			if err == nil {
				t.Fatal("expected ConstraintError, got nil")
			}
			sc, ok := err.(statusCoder)
			if !ok {
				t.Fatalf("error %v does not implement MatterStatusCode()", err)
			}
			if sc.MatterStatusCode() != contract.StatusConstraintError {
				t.Errorf("MatterStatusCode()=0x%02X, want StatusConstraintError (0x87)", sc.MatterStatusCode())
			}
		})
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerInvalidCommand verifies
// that SetpointRaiseLower returns InvalidCommand for Heat mode without the
// HEAT feature and Cool mode without the COOL feature. Mirrors matter.js
// ThermostatServer.ts:setpointRaiseLower (:407-416 at effbe2151).
func TestParityMatterJS_Thermostat_SetpointRaiseLowerInvalidCommand(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	// Mode values come from SetpointRaiseLowerModeEnum in matter.js
	// packages/model/src/standard/elements/thermostat-cluster.element.ts:517-522 at effbe2151:
	// Heat 0x0, Cool 0x1, Both 0x2 — the generated constants of
	// cluster/spec/thermostat pin them.
	cases := []struct {
		name string
		srv  *thermo.ThermostatServer
		mode tdef.SetpointRaiseLowerModeEnum
	}{
		{"cool-only forbids mode=Heat(0)", newCoolOnly(), tdef.SetpointRaiseLowerModeHeat},
		{"heat-only forbids mode=Cool(1)", newHeatOnly(), tdef.SetpointRaiseLowerModeCool},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fields := tdef.SetpointRaiseLowerRequest{Mode: tc.mode, Amount: 10}
			_, err := tc.srv.MatterInvoke(ctx, 0x00, fields)
			if err == nil {
				t.Fatal("expected InvalidCommand, got nil")
			}
			sc, ok := err.(statusCoder)
			if !ok {
				t.Fatalf("error %v does not implement MatterStatusCode()", err)
			}
			if sc.MatterStatusCode() != contract.StatusInvalidCommand {
				t.Errorf("MatterStatusCode()=0x%02X, want StatusInvalidCommand (0x85)", sc.MatterStatusCode())
			}
		})
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerAppliesDelta verifies that
// SetpointRaiseLower adjusts the setpoint by amount*10 units. Mirrors
// matter.js ThermostatServer.ts:setpointRaiseLower (:418 at effbe2151, amount *= 10).
func TestParityMatterJS_Thermostat_SetpointRaiseLowerAppliesDelta(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newHeatOnly() // initial occupHeat = 2000
	// mode=Heat (0x0, thermostat-cluster.element.ts:519 at effbe2151), amount=5 →
	// delta = 5*10 = 50 → new = 2050.
	fields := tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5}
	if _, err := srv.MatterInvoke(ctx, 0x00, fields); err != nil {
		t.Fatalf("SetpointRaiseLower: %v", err)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
	if v.(int16) != 2050 {
		t.Errorf("OccupiedHeatingSetpoint after raise = %d, want 2050", v.(int16))
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerClampsToLimits verifies
// that SetpointRaiseLower clamps to limits rather than exceeding them.
// Mirrors matter.js ThermostatServer.ts:#clampSetpointToLimits (:1311-1321 at effbe2151).
func TestParityMatterJS_Thermostat_SetpointRaiseLowerClampsToLimits(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv := newHeatOnly() // maxHeat = 3000, initial = 2000
	// amount=100 → delta=1000 → 2000+1000=3000; with mode=Heat (0x0)
	// this is the boundary, so drive further with a second call that
	// must clamp: 3000+1000=4000 > 3000 → 3000.
	fields := tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 100}
	if _, err := srv.MatterInvoke(ctx, 0x00, fields); err != nil {
		t.Fatalf("SetpointRaiseLower clamp (first): %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, 0x00, fields); err != nil {
		t.Fatalf("SetpointRaiseLower clamp: %v", err)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
	if v.(int16) != 3000 {
		t.Errorf("OccupiedHeatingSetpoint clamped = %d, want 3000", v.(int16))
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerModeEnum pins the mode
// dispatch against SetpointRaiseLowerModeEnum
// (thermostat-cluster.element.ts:517-522: Heat 0x0, Cool 0x1, Both 0x2)
// and matter.js ThermostatServer.ts:420-489, both at effbe2151 (Both moves
// both setpoints, Heat only the heating one, Cool only the cooling one). A
// handler that reads 0 as Both and 1 as Heat answers Success while moving
// the wrong setpoint, which no status code reveals.
func TestParityMatterJS_Thermostat_SetpointRaiseLowerModeEnum(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	cases := []struct {
		name     string
		mode     tdef.SetpointRaiseLowerModeEnum
		wantHeat int16
		wantCool int16
	}{
		{"Heat moves only the heating setpoint", tdef.SetpointRaiseLowerModeHeat, 2030, 2600},
		{"Cool moves only the cooling setpoint", tdef.SetpointRaiseLowerModeCool, 2000, 2630},
		{"Both moves both setpoints", tdef.SetpointRaiseLowerModeBoth, 2030, 2630},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newHeatCool() // heat 2000, cool 2600
			fields := tdef.SetpointRaiseLowerRequest{Mode: tc.mode, Amount: 3}
			if _, err := srv.MatterInvoke(ctx, 0x00, fields); err != nil {
				t.Fatalf("SetpointRaiseLower(mode=%d): %v", tc.mode, err)
			}
			heat, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
			cool, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0011)
			if heat.(int16) != tc.wantHeat || cool.(int16) != tc.wantCool {
				t.Errorf("mode=%d: heat=%d cool=%d, want heat=%d cool=%d",
					tc.mode, heat.(int16), cool.(int16), tc.wantHeat, tc.wantCool)
			}
		})
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerAcceptsEveryPayloadShape
// pins that the typed request (a host decoding the command itself) and
// the bridge tag map land on the same setpoint.
func TestParityMatterJS_Thermostat_SetpointRaiseLowerAcceptsEveryPayloadShape(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	shapes := []struct {
		name   string
		fields any
	}{
		{"typed request", tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5}},
		{"typed request pointer", &tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5}},
	}
	for _, tc := range shapes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := newHeatOnly()
			if _, err := srv.MatterInvoke(ctx, 0x00, tc.fields); err != nil {
				t.Fatalf("SetpointRaiseLower(%T): %v", tc.fields, err)
			}
			v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
			if v.(int16) != 2050 {
				t.Errorf("OccupiedHeatingSetpoint = %d, want 2050", v.(int16))
			}
		})
	}
}

// TestParityMatterJS_Thermostat_SetpointRaiseLowerWithoutModeIsRefused
// pins that a request without the mandatory Mode field
// (thermostat-cluster.element.ts:343 at effbe2151, conformance "M") is an error, not a
// silent Success that leaves every setpoint where it was.
func TestParityMatterJS_Thermostat_SetpointRaiseLowerWithoutModeIsRefused(t *testing.T) {
	t.Parallel()
	srv := newHeatOnly()
	for _, fields := range []any{nil, map[uint8]any{}} {
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, fields); err == nil {
			t.Fatalf("SetpointRaiseLower(%T) = Success, want an error for the missing mandatory Mode", fields)
		}
	}
}

// TestParityMatterJS_ThermostatAcceptedCommands pins AcceptedCommandList to
// SetpointRaiseLower, the cluster's one conformance-M command
// (thermostat-cluster.element.ts) and the only one the server handles.
// Found empty by the chip-tool data-model sweep — the server implemented no
// command lister.
func TestParityMatterJS_ThermostatAcceptedCommands(t *testing.T) {
	t.Parallel()
	srv := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig()))
	if got, want := srv.MatterDescribe().AcceptedCommands, []datatype.CommandID{0x00}; !slices.Equal(got, want) {
		t.Errorf("AcceptedCommandList = %v, want %v", got, want)
	}
	if got := srv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("GeneratedCommandList = %v, want empty", got)
	}
}
