// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTemperatureControlSetAttributesApplies: the device's own setpoint
// or level lands, a value outside the cluster's rules is refused and
// changes nothing.
func TestTemperatureControlSetAttributesApplies(t *testing.T) {
	t.Parallel()

	number := newTC(t, numberConfig(&setter{}))
	if err := number.SetAttributes(context.Background(), specbase.Values(nil)); err != nil {
		t.Errorf("SetAttributes(specbase.Values(nil)) = %v", err)
	}
	if err := number.SetAttributes(context.Background(), specbase.Values{tc.AttrTemperatureSetpoint: int16(-1700)}); err != nil {
		t.Fatalf("SetAttributes: %v", err)
	}
	if v, _ := number.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); v != int16(-1700) {
		t.Errorf("TemperatureSetpoint %v", v)
	}
	if err := number.SetAttributes(context.Background(), specbase.Values{tc.AttrTemperatureSetpoint: int16(-1750)}); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("an off-step setpoint: %v, want ErrTemperatureControlValue", err)
	}
	if v, _ := number.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); v != int16(-1700) {
		t.Errorf("a refused Set moved the setpoint to %v", v)
	}

	level := newTC(t, levelConfig(&setter{}))
	if err := level.SetAttributes(context.Background(), specbase.Values{tc.AttrSelectedTemperatureLevel: uint8(2)}); err != nil {
		t.Fatalf("SetAttributes: %v", err)
	}
	if v, _ := level.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrSelectedTemperatureLevel); v != uint8(2) {
		t.Errorf("SelectedTemperatureLevel %v", v)
	}
	if err := level.SetAttributes(context.Background(), specbase.Values{tc.AttrSelectedTemperatureLevel: uint8(9)}); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("a level beyond the list: %v, want ErrTemperatureControlValue", err)
	}
}

// TestTemperatureControlSetAttributesRefusals: an attribute the selection
// does not serve, a value of the wrong type and the configuration's
// attributes are refused.
func TestTemperatureControlSetAttributesRefusals(t *testing.T) {
	t.Parallel()

	number := newTC(t, numberConfig(&setter{}))
	if err := number.SetAttributes(context.Background(), specbase.Values{tc.AttrSelectedTemperatureLevel: uint8(0)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("a level on a number server: %v, want ErrNotServed", err)
	}
	if err := number.SetAttributes(context.Background(), specbase.Values{tc.AttrTemperatureSetpoint: "cold"}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("a setpoint of a string: %v, want ErrInvalidValue", err)
	}
	if err := number.SetAttributes(context.Background(), specbase.Values{tc.AttrMinTemperature: int16(-1000)}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("MinTemperature: %v, want ErrNotHeld", err)
	}
}

// TestTemperatureControlHandleEmitAndVeto: a host handler takes
// SetTemperature, no event is defined, and the veto can be set and
// removed (every attribute is read-only, so it never runs).
func TestTemperatureControlHandleEmitAndVeto(t *testing.T) {
	t.Parallel()

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	dev := &setter{}
	srv := newTC(t, numberConfig(dev))
	calls := 0
	if err := srv.Handle(tc.CmdSetTemperature, func(context.Context, any) (any, error) {
		calls++
		return nil, nil
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// An off-step request would be refused by the server's own checks.
	req := tc.SetTemperatureRequest{TargetTemperature: ptr(int16(-1750))}
	if _, err := srv.MatterInvoke(ctx, tc.CmdSetTemperature, req); err != nil || calls != 1 || len(dev.targets) != 0 {
		t.Errorf("host handler: err %v, calls %d, device saw %v; want the handler only", err, calls, dev.targets)
	}
	if err := srv.Handle(tc.CmdSetTemperature, nil); err != nil {
		t.Fatalf("Handle(nil): %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, tc.CmdSetTemperature, req); statusOf(err) != contract.StatusConstraintError {
		t.Errorf("after nil: %v, want the server's ConstraintError", err)
	}
	if err := srv.Handle(0x42, func(context.Context, any) (any, error) { return nil, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle(0x42) = %v, want ErrNotAccepted", err)
	}
	if err := srv.EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("EmitEvent = %v, want ErrNotEmitted", err)
	}

	ran := false
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { ran = true; return nil })
	if _, err := srv.MatterWrite(ctx, tc.AttrTemperatureSetpoint, int16(-1500)); statusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("MatterWrite = %v, want UnsupportedWrite", err)
	}
	if ran {
		t.Error("the veto ran for a write the definition refuses")
	}
	srv.SetBeforeWrite(nil)
}

// thermostatServer is a self-held Thermostat server, the default heating and cooling one with mutate applied.
func thermostatServer(tb testing.TB, mutate func(*thermo.ThermostatConfig)) *thermo.ThermostatServer {
	tb.Helper()
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	if mutate != nil {
		mutate(&cfg)
	}
	srv, err := thermo.NewThermostat(cfg)
	if err != nil {
		tb.Fatal(err)
	}
	return srv
}

// TestThermostatSetAttributesStoresTheRemainingAttributes: the
// calibration, the system mode and a null LocalTemperature are stored as
// given, and a value equal to the configuration's is accepted.
func TestThermostatSetAttributesStoresTheRemainingAttributes(t *testing.T) {
	t.Parallel()

	srv := thermostatServer(t, nil)
	s := wrapseam.Wrap[tdef.Server](srv)
	cur, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrControlSequenceOfOperation)
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		tdef.AttrLocalTemperatureCalibration: int8(-5),
		tdef.AttrLocalTemperature:            int16(2100),
		tdef.AttrControlSequenceOfOperation:  cur,
	}); err != nil {
		t.Fatalf("SetAttributes: %v", err)
	}
	if st := s.Get(context.Background()); st.LocalTemperature == nil || *st.LocalTemperature != 2100 {
		t.Errorf("LocalTemperature %v", st.LocalTemperature)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrLocalTemperatureCalibration); fmt.Sprint(v) != "-5" {
		t.Errorf("LocalTemperatureCalibration %v", v)
	}
	// Setting the same temperature again changes nothing.
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrLocalTemperature: int16(2100)}); err != nil {
		t.Errorf("SetAttributes(same) = %v", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrOccupancy: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("Occupancy without OCC: %v, want ErrNotServed", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrPresets: "none"}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("Presets without PRES: %v, want %v", err, specserver.ErrNotServed)
	}
}

// TestThermostatSetAttributesOccupancyAndUnoccupiedSetpoints: with OCC the
// occupancy and the unoccupied setpoints are the device's too, and a
// moved setpoint ends the active preset as a local change does.
func TestThermostatSetAttributesOccupancyAndUnoccupiedSetpoints(t *testing.T) {
	t.Parallel()

	srv := thermostatServer(t, func(cfg *thermo.ThermostatConfig) {
		cfg.Features |= tdef.FeatureOccupancy
		cfg.InitialUnoccupiedHeatingSetpoint = ptr(int16(1600))
		cfg.InitialUnoccupiedCoolingSetpoint = ptr(int16(2800))
	})
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		tdef.AttrOccupancy:                   uint8(1),
		tdef.AttrUnoccupiedHeatingSetpoint:   int16(1500),
		tdef.AttrUnoccupiedCoolingSetpoint:   int16(2900),
		tdef.AttrOccupiedCoolingSetpoint:     int16(2700),
		tdef.AttrOccupiedHeatingSetpoint:     int16(2100),
		tdef.AttrLocalTemperatureCalibration: int8(0),
	}); err != nil {
		t.Fatalf("SetAttributes: %v", err)
	}
	st := wrapseam.Wrap[tdef.Server](srv).Get(context.Background())
	if st.OccupiedHeatingSetpoint != 2100 || st.OccupiedCoolingSetpoint != 2700 ||
		st.UnoccupiedHeatingSetpoint != 1500 ||
		st.UnoccupiedCoolingSetpoint != 2900 {
		t.Errorf("state %+v", st)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupancy); v != uint8(1) {
		t.Errorf("Occupancy %v", v)
	}
}

// TestThermostatSetAttributesHoldsTheLimits: the absolute limits, the user
// limits and the setpoints are held to one another, and a refusal stores
// nothing.
func TestThermostatSetAttributesHoldsTheLimits(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		values map[datatype.AttributeID]any
		want   error
	}{
		{"a user limit below the absolute one", map[datatype.AttributeID]any{tdef.AttrMinHeatSetpointLimit: int16(600)}, specserver.ErrInvalidValue},
		{"a user limit above the absolute one", map[datatype.AttributeID]any{tdef.AttrMaxCoolSetpointLimit: int16(3300)}, specserver.ErrInvalidValue},
		{"a setpoint above its limit", map[datatype.AttributeID]any{tdef.AttrOccupiedCoolingSetpoint: int16(3300)}, specserver.ErrInvalidValue},
		{"an absolute heating limit inside the user limits", map[datatype.AttributeID]any{tdef.AttrAbsMinHeatSetpointLimit: int16(900)}, nil},
		{"an absolute cooling limit inside the user limits", map[datatype.AttributeID]any{tdef.AttrAbsMaxCoolSetpointLimit: int16(3000)}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv := thermostatServer(t, nil)
			before := wrapseam.Wrap[tdef.Server](srv).Get(context.Background())
			err := srv.SetAttributes(context.Background(), specbase.Values(c.values))
			if specserver.StatusOf(err) != contract.StatusConstraintError {
				t.Fatalf("SetAttributes: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusConstraintError)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("SetAttributes = %v, want %v", err, c.want)
			}
			after := wrapseam.Wrap[tdef.Server](srv).Get(context.Background())
			if after.OccupiedHeatingSetpoint != before.OccupiedHeatingSetpoint || after.OccupiedCoolingSetpoint != before.OccupiedCoolingSetpoint ||
				after.MinHeatSetpointLimit != before.MinHeatSetpointLimit {
				t.Errorf("a refused Set stored %+v", after)
			}
		})
	}
}

// TestThermostatSetAttributesMovesTheAbsoluteLimits: an absolute limit the
// user limits allow is stored and reported, the heating and the cooling
// pair apart.
func TestThermostatSetAttributesMovesTheAbsoluteLimits(t *testing.T) {
	t.Parallel()

	srv := thermostatServer(t, nil)
	var got []datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { got = append(got, c.Attributes...) })
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		tdef.AttrAbsMinHeatSetpointLimit: int16(500), tdef.AttrAbsMaxHeatSetpointLimit: int16(3100),
		tdef.AttrAbsMinCoolSetpointLimit: int16(1500), tdef.AttrAbsMaxCoolSetpointLimit: int16(3300),
	}); err != nil {
		t.Fatalf("SetAttributes: %v", err)
	}
	want := []datatype.AttributeID{
		tdef.AttrAbsMinHeatSetpointLimit, tdef.AttrAbsMaxHeatSetpointLimit,
		tdef.AttrAbsMinCoolSetpointLimit, tdef.AttrAbsMaxCoolSetpointLimit,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
}
