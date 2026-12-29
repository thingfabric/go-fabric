// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// Attribute ids (thermostat-cluster.element.ts).
const (
	attrOccupiedCooling datatype.AttributeID = 0x0011
	attrOccupiedHeating datatype.AttributeID = 0x0012
	attrMinHeatLimit    datatype.AttributeID = 0x0015
	attrMaxHeatLimit    datatype.AttributeID = 0x0016
	attrMinCoolLimit    datatype.AttributeID = 0x0017
	attrMaxCoolLimit    datatype.AttributeID = 0x0018
)

func isConstraintError(err error) bool {
	var st interface{ MatterStatusCode() contract.Status }
	return errors.As(err, &st) && st.MatterStatusCode() == contract.StatusConstraintError
}

// TestParityMatterJS_Thermostat_SetpointLimitWrites mirrors matter.js
// ThermostatServer.ts #assertLimitWithinAbs and #reconcileSetpoints
// (chip FixUserLimits / FixUserLimitDeadband / FixRange) on the default
// HEAT+COOL+AUTO thermostat: abs heat 700-3000, abs cool 1600-3200,
// deadband 2.0 °C, occupied 2000 / 2600 (TC-TSTAT-2.2).
func TestParityMatterJS_Thermostat_SetpointLimitWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	t.Run("a limit inside the absolute range is accepted", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		if _, err := s.MatterWrite(ctx, attrMinHeatLimit, int16(701)); err != nil {
			t.Fatalf("MinHeatSetpointLimit=701: %v", err)
		}
		if got := readInt16(t, s, attrMinHeatLimit); got != 701 {
			t.Fatalf("MinHeatSetpointLimit = %d, want 701", got)
		}
	})

	t.Run("a limit outside the absolute range is a ConstraintError", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		for _, w := range []struct {
			id datatype.AttributeID
			v  int16
		}{{attrMinHeatLimit, 699}, {attrMaxHeatLimit, 3001}, {attrMinCoolLimit, 1599}, {attrMaxCoolLimit, 3201}} {
			if _, err := s.MatterWrite(ctx, w.id, w.v); !isConstraintError(err) {
				t.Errorf("write 0x%04X=%d: %v, want ConstraintError", w.id, w.v, err)
			}
		}
	})

	t.Run("a min limit above the max limit drags the max along", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		if _, err := s.MatterWrite(ctx, attrMaxHeatLimit, int16(1500)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MatterWrite(ctx, attrMinHeatLimit, int16(1800)); err != nil {
			t.Fatal(err)
		}
		if got := readInt16(t, s, attrMaxHeatLimit); got != 1800 {
			t.Errorf("MaxHeatSetpointLimit = %d, want 1800 (raised to the new min)", got)
		}
	})

	t.Run("a raised max heat limit pushes the max cool limit by the deadband", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		if _, err := s.MatterWrite(ctx, attrMaxCoolLimit, int16(2800)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.MatterWrite(ctx, attrMaxHeatLimit, int16(2700)); err != nil {
			t.Fatal(err)
		}
		if got := readInt16(t, s, attrMaxCoolLimit); got != 2900 {
			t.Errorf("MaxCoolSetpointLimit = %d, want 2900 (2700 + deadband)", got)
		}
	})

	t.Run("a heating setpoint inside the deadband pushes the cooling setpoint", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		var reported [][]datatype.AttributeID
		s.OnAttributeChange(func(_ context.Context, change contract.Change) {
			ids := change.Attributes
			reported = append(reported, ids)
		})
		if _, err := s.MatterWrite(ctx, attrOccupiedHeating, int16(2500)); err != nil {
			t.Fatal(err)
		}
		if got := readInt16(t, s, attrOccupiedCooling); got != 2700 {
			t.Errorf("OccupiedCoolingSetpoint = %d, want 2700 (2500 + deadband)", got)
		}
		// One change from the write: the written OccupiedHeatingSetpoint
		// and the pushed OccupiedCoolingSetpoint.
		if len(reported) != 1 || !slices.Equal(reported[0], []datatype.AttributeID{attrOccupiedCooling, attrOccupiedHeating}) {
			t.Errorf("reported %v, want the written OccupiedHeatingSetpoint and the pushed OccupiedCoolingSetpoint once", reported)
		}
	})

	t.Run("a lowered max heat limit crops the heating setpoint", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		if _, err := s.MatterWrite(ctx, attrMaxHeatLimit, int16(1800)); err != nil {
			t.Fatal(err)
		}
		if got := readInt16(t, s, attrOccupiedHeating); got != 1800 {
			t.Errorf("OccupiedHeatingSetpoint = %d, want 1800 (cropped to the new max)", got)
		}
	})

	t.Run("a setpoint outside its limits stays a ConstraintError", func(t *testing.T) {
		t.Parallel()
		s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
		if _, err := s.MatterWrite(ctx, attrOccupiedHeating, int16(699)); !isConstraintError(err) {
			t.Errorf("OccupiedHeatingSetpoint=699: %v, want ConstraintError", err)
		}
	})
}

// TestParityMatterJS_Thermostat_ReconcileSequences drives the coupled
// repairs of matter.js #fixUserLimits, #fixLimitDeadband and
// #fixSetpointRange branch by branch: each case writes a sequence and reads
// back the six reconciled values.
func TestParityMatterJS_Thermostat_ReconcileSequences(t *testing.T) {
	t.Parallel()
	type write struct {
		id uint32
		v  int16
	}
	type want struct{ minHeat, maxHeat, minCool, maxCool, occHeat, occCool int16 }
	cases := []struct {
		name   string
		cfg    func(*thermo.ThermostatConfig)
		writes []write
		want   want
	}{
		{
			name:   "max heat below min heat drags min heat down",
			writes: []write{{uint32(attrMinHeatLimit), 1500}, {uint32(attrMaxHeatLimit), 1400}},
			want:   want{1400, 1400, 1700, 3200, 1400, 2600},
		},
		{
			name:   "lowered max cool pushes max heat down",
			writes: []write{{uint32(attrMaxCoolLimit), 2700}},
			want:   want{700, 2500, 1600, 2700, 2000, 2600},
		},
		{
			name:   "max heat past the cool range pins max cool and pulls max heat back",
			cfg:    func(c *thermo.ThermostatConfig) { c.AbsMaxCoolSetpointLimit = 3100 },
			writes: []write{{uint32(attrMaxHeatLimit), 3000}},
			want:   want{700, 2900, 1600, 3100, 2000, 2600},
		},
		{
			name:   "raised min heat pushes min cool up",
			writes: []write{{uint32(attrMinHeatLimit), 1500}},
			want:   want{1500, 3000, 1700, 3200, 2000, 2600},
		},
		{
			name:   "min cool below the heat range pins min heat and pushes min cool",
			cfg:    func(c *thermo.ThermostatConfig) { c.AbsMinHeatSetpointLimit = 1500 },
			writes: []write{{uint32(attrMinCoolLimit), 1600}},
			want:   want{1500, 3000, 1700, 3200, 2000, 2600},
		},
		{
			name:   "cooling setpoint inside the deadband pushes the heating setpoint",
			writes: []write{{uint32(attrOccupiedCooling), 2100}},
			want:   want{700, 3000, 1600, 3200, 1900, 2100},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			s := mustServer(thermo.NewThermostat(cfg))
			for _, w := range c.writes {
				if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(w.id), w.v); err != nil {
					t.Fatalf("write 0x%04X=%d: %v", w.id, w.v, err)
				}
			}
			got := want{
				readInt16(t, s, attrMinHeatLimit), readInt16(t, s, attrMaxHeatLimit),
				readInt16(t, s, attrMinCoolLimit), readInt16(t, s, attrMaxCoolLimit),
				readInt16(t, s, attrOccupiedHeating), readInt16(t, s, attrOccupiedCooling),
			}
			if got != c.want {
				t.Errorf("after %v: %+v, want %+v", c.writes, got, c.want)
			}
		})
	}
}

// TestThermostat_SetpointWriteRefusals: a setpoint of an absent feature and
// a non-numeric value are refused before any reconcile.
func TestThermostat_SetpointWriteRefusals(t *testing.T) {
	t.Parallel()
	heatOnly := thermo.DefaultThermostatConfig(versiontest.Profile())
	heatOnly.Features = tdef.FeatureHeating
	s := mustServer(thermo.NewThermostat(heatOnly))
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attrMinCoolLimit, int16(1700)); err == nil {
		t.Error("a cool limit was written on a heat-only thermostat")
	}
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attrMinHeatLimit, "warm"); err == nil {
		t.Error("a non-numeric limit was accepted")
	}
}

// TestParityMatterJS_Thermostat_IgnoredWrites: ControlSequenceOfOperation
// and MinSetpointDeadBand are "optionally writeable" and a write is
// silently ignored — matter.js #ensureControlSequenceOfOperationNotWritable
// / #ensureMinSetpointDeadBandNotWritable — while the type constraints
// still answer ConstraintError (TC-TSTAT-2.2 steps 11-12).
func TestParityMatterJS_Thermostat_IgnoredWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
	const csoo, deadband uint32 = 0x001B, 0x0019
	before, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(csoo))
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(csoo), uint8(4)); err != nil {
		t.Fatalf("write ControlSequenceOfOperation=4: %v", err)
	}
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(csoo), uint8(2)); err != nil {
		t.Fatalf("write ControlSequenceOfOperation=2: %v", err)
	}
	if after, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(csoo)); after != before {
		t.Errorf("ControlSequenceOfOperation changed %v -> %v; the write must be ignored", before, after)
	}
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(csoo), uint8(6)); !isConstraintError(err) {
		t.Errorf("ControlSequenceOfOperation=6: %v, want ConstraintError", err)
	}
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(deadband), int16(5)); err != nil {
		t.Fatalf("write MinSetpointDeadBand=5: %v", err)
	}
	if v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(deadband)); v != int8(20) {
		t.Errorf("MinSetpointDeadBand = %v after an ignored write, want 20", v)
	}
	for _, bad := range []int16{-1, 128} {
		if _, err := s.MatterWrite(ctx, datatype.AttributeID(deadband), bad); !isConstraintError(err) {
			t.Errorf("MinSetpointDeadBand=%d: %v, want ConstraintError", bad, err)
		}
	}
	heatOnly := thermo.DefaultThermostatConfig(versiontest.Profile())
	heatOnly.Features = tdef.FeatureHeating
	if _, err := mustServer(thermo.NewThermostat(heatOnly)).MatterWrite(ctx, datatype.AttributeID(deadband), int16(5)); specserver.StatusOf(err) != contract.StatusUnsupportedAttribute {
		t.Errorf("MinSetpointDeadBand written without AUTO: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedAttribute)
	}
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(csoo), "x"); err == nil {
		t.Error("a non-numeric ControlSequenceOfOperation was accepted")
	}
	if _, err := s.MatterWrite(ctx, datatype.AttributeID(deadband), "x"); err == nil {
		t.Error("a non-numeric MinSetpointDeadBand was accepted")
	}
}

// TestParityMatterJS_Thermostat_StartupReconciliation mirrors matter.js
// 2fc8945be packages/node/test/behaviors/thermostat/ThermostatBehaviorTest.ts
// "startup reconciliation" (:84-169) over ThermostatServer.ts:1474-1501
// (#reconcileInitialSetpoints): New repairs a configuration that violates
// the setpoint rules, preferring the heating side, and refuses one it
// cannot repair. The configuration here sets no user limits, which then start
// at the absolute ones, and keeps the default deadband of 2.0 °C: the cases
// that set user limits or another deadband are run on the absolute limits
// instead. "clears the active preset when it adjusts a setpoint" (:152-168)
// is not here but in thermostat_behavior_parity_matterjs_test.go. The
// unordered absolute limits are from "startup limit validation" (:191-200);
// the heating-only case is this module's.
func TestParityMatterJS_Thermostat_StartupReconciliation(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, s *thermo.ThermostatServer, attrID datatype.AttributeID) int16 {
		t.Helper()
		v, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
		if !ok {
			t.Fatalf("attribute 0x%04X not served", attrID)
		}
		return v.(int16)
	}
	for _, tc := range []struct {
		name string
		edit func(*thermo.ThermostatConfig)
		want map[uint32]int16
	}{
		{
			name: "moves the cooling setpoint when the setpoints violate the deadband",
			edit: func(c *thermo.ThermostatConfig) { c.InitialHeatingSetpoint, c.InitialCoolingSetpoint = 2100, 2200 },
			want: map[uint32]int16{uint32(attrOccupiedHeating): 2100, uint32(attrOccupiedCooling): 2300},
		},
		{
			name: "clamps a setpoint outside its limits and moves the cooling setpoint to keep the deadband",
			edit: func(c *thermo.ThermostatConfig) { c.InitialHeatingSetpoint = 3100 },
			want: map[uint32]int16{uint32(attrOccupiedHeating): 3000, uint32(attrOccupiedCooling): 3200},
		},
		{
			// At the absolute limit: the cool limit moves up.
			name: "raises the cool limit when it can keep the deadband within its absolute limits",
			edit: func(c *thermo.ThermostatConfig) { c.AbsMinHeatSetpointLimit = 1500 },
			want: map[uint32]int16{uint32(attrMinHeatLimit): 1500, uint32(attrMinCoolLimit): 1700},
		},
		{
			// At the default deadband: the heat limit is pulled back.
			name: "pulls a heat limit back when the cool limit cannot keep the deadband",
			edit: func(c *thermo.ThermostatConfig) { c.AbsMaxHeatSetpointLimit = 3500 },
			want: map[uint32]int16{uint32(attrMaxCoolLimit): 3200, uint32(attrMaxHeatLimit): 3000},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
			tc.edit(&cfg)
			s, err := thermo.NewThermostat(cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			for attrID, want := range tc.want {
				if got := read(t, s, datatype.AttributeID(attrID)); got != want {
					t.Errorf("attribute 0x%04X = %d, want %d", attrID, got, want)
				}
			}
			if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), attrOccupiedHeating, int16(2200)); err != nil {
				t.Errorf("a setpoint write after the repair: %v", err)
			}
		})
	}

	t.Run("a heating-only setpoint above its limit is cropped", func(t *testing.T) {
		t.Parallel()
		s, err := thermo.NewThermostat(thermo.ThermostatConfig{
			Version:                 versiontest.Profile(),
			Features:                tdef.FeatureHeating,
			AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000,
			InitialHeatingSetpoint: 3500,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if got := read(t, s, attrOccupiedHeating); got != 3000 {
			t.Errorf("OccupiedHeatingSetpoint = %d, want 3000", got)
		}
	})

	t.Run("fails with the violated condition when the absolute limits leave no room for the deadband", func(t *testing.T) {
		t.Parallel()
		cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
		cfg.AbsMinHeatSetpointLimit, cfg.AbsMaxCoolSetpointLimit = 2900, 3000
		cfg.InitialHeatingSetpoint, cfg.InitialCoolingSetpoint = 2900, 3000
		_, err := thermo.NewThermostat(cfg)
		if !errors.Is(err, thermo.ErrSetpoints) {
			t.Fatalf("New = %v, want ErrSetpoints", err)
		}
		const want = "cannot be fixed: maxCoolSetpointLimit (3000) - maxHeatSetpointLimit (3000) is below the deadband (200); after adjusting,"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	})

	t.Run("fails for unordered absolute limits", func(t *testing.T) {
		t.Parallel()
		cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
		cfg.AbsMinHeatSetpointLimit, cfg.AbsMaxHeatSetpointLimit = 2500, 2000
		_, err := thermo.NewThermostat(cfg)
		if !errors.Is(err, thermo.ErrSetpoints) {
			t.Fatalf("New = %v, want ErrSetpoints", err)
		}
		const want = "absMinHeatSetpointLimit (2500) is above absMaxHeatSetpointLimit (2000)"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	})
}
