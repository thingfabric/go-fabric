// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// callingSink runs call inside every SetSetpoint.
type callingSink struct {
	tdef.Sink
	call func(ctx context.Context)
}

func (s *callingSink) SetSetpoint(ctx context.Context, _ datatype.AttributeID, _ int16, _ []tdef.SetpointChange) error {
	s.call(ctx)
	return nil
}

// TestSettersInsideTheSink: a setter that takes its turn behind the running
// write is refused from inside the Sink's call instead of waiting for it, one
// that confirms a held value is not, and the call's context is any other once
// the write returned.
func TestSettersInsideTheSink(t *testing.T) {
	t.Parallel()
	presetTypes := []tdef.PresetTypeStruct{{PresetScenario: tdef.PresetScenarioOccupied, NumberOfPresets: 4}}
	for name, c := range map[string]struct {
		call func(context.Context, *thermo.ThermostatServer) error
		want error
	}{
		"SetPresets":            {func(ctx context.Context, s *thermo.ThermostatServer) error { return s.SetPresets(ctx, nil) }, thermo.ErrInCommand},
		"SetActivePresetHandle": {func(ctx context.Context, s *thermo.ThermostatServer) error { return s.SetActivePresetHandle(ctx, nil) }, thermo.ErrInCommand},
		"ActivatePreset":        {func(ctx context.Context, s *thermo.ThermostatServer) error { return s.ActivatePreset(ctx, nil) }, thermo.ErrInCommand},
		"SetAbsoluteSetpointLimit": {func(ctx context.Context, s *thermo.ThermostatServer) error {
			return s.SetAbsoluteSetpointLimit(ctx, tdef.AttrAbsMaxHeatSetpointLimit, 3000)
		}, thermo.ErrInCommand},
		"SetAttributes": {func(ctx context.Context, s *thermo.ThermostatServer) error {
			return s.SetAttributes(ctx, specbase.Values{tdef.AttrActivePresetHandle: []byte(nil)})
		}, thermo.ErrInCommand},
		"a command": {func(ctx context.Context, s *thermo.ThermostatServer) error {
			_, err := s.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 1})
			return err
		}, thermo.ErrInCommand},
		"a write": {func(ctx context.Context, s *thermo.ThermostatServer) error {
			_, err := s.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int64(2300))
			return err
		}, thermo.ErrInCommand},
		"SetOccupiedHeatingSetpoint": {func(ctx context.Context, s *thermo.ThermostatServer) error {
			s.SetOccupiedHeatingSetpoint(ctx, 2200)
			return nil
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var srv *thermo.ThermostatServer
				var got error
				var kept context.Context
				calls := 0
				sink := &callingSink{call: func(ctx context.Context) {
					calls++
					if calls == 1 {
						kept, got = ctx, c.call(ctx, srv)
					}
				}}
				srv = mustNew(t, thermo.ThermostatConfig{NumberOfPresets: 4, PresetTypes: presetTypes, AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000, InitialHeatingSetpoint: 2000, Version: versiontest.Profile(), Features: tdef.FeatureHeating | tdef.FeaturePresets, Sink: sink})
				if _, err := srv.MatterWrite(context.Background(), tdef.AttrOccupiedHeatingSetpoint, int64(2100)); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(got, c.want) {
					t.Errorf("inside the call: %v, want %v", got, c.want)
				}
				if v, _ := srv.MatterRead(context.Background(), tdef.AttrOccupiedHeatingSetpoint); v != any(int16(2100)) {
					t.Errorf("OccupiedHeatingSetpoint %v, want the written 2100", v)
				}
				if err := c.call(kept, srv); err != nil {
					t.Errorf("after the write: %v", err)
				}
			})
		})
	}
}
