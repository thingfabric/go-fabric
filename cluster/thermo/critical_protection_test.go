// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestCriticalProtections: the two attributes of Matter 1.7 are served when
// the host states them, start at its value and follow what it sets.
func TestCriticalProtections(t *testing.T) {
	cfg := thermo.DefaultThermostatConfig(versiontest.Of("1.7"))
	cfg.Features = tdef.FeatureHeating | tdef.FeatureCooling
	cfg.CriticalFreezeProtection, cfg.CriticalOverheatProtection = new(false), new(true)
	s, err := thermo.NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	read := func(id datatype.AttributeID, want any, served bool) {
		t.Helper()
		if v, ok := s.MatterRead(t.Context(), id); ok != served || v != want {
			t.Errorf("attribute 0x%04X = %v, %v, want %v, %v", id, v, ok, want, served)
		}
	}
	read(tdef.AttrCriticalFreezeProtection, false, true)
	read(tdef.AttrCriticalOverheatProtection, true, true)

	var told []datatype.AttributeID
	s.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes...) })
	if err := s.SetAttributes(t.Context(), tdef.Patch{CriticalFreezeProtection: new(true), CriticalOverheatProtection: new(true)}); err != nil {
		t.Fatal(err)
	}
	read(tdef.AttrCriticalFreezeProtection, true, true)
	if !slices.Equal(told, []datatype.AttributeID{tdef.AttrCriticalFreezeProtection}) {
		t.Errorf("told of %v, want CriticalFreezeProtection alone", told)
	}
	if _, err := s.MatterWrite(t.Context(), tdef.AttrCriticalFreezeProtection, false); im.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("a controller's write answers %v, want UNSUPPORTED_WRITE", err)
	}

	cfg.CriticalFreezeProtection, cfg.CriticalOverheatProtection = nil, nil
	if s, err = thermo.NewThermostat(cfg); err != nil {
		t.Fatal(err)
	}
	read(tdef.AttrCriticalFreezeProtection, nil, false)
	if err := s.SetAttributes(t.Context(), tdef.Patch{CriticalOverheatProtection: new(true)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("a value for one that is not served: %v, want ErrNotServed", err)
	}
}

// TestCriticalProtectionsNeedTheirFeatureAndVersion: what lacks the attribute
// refuses it.
func TestCriticalProtectionsNeedTheirFeatureAndVersion(t *testing.T) {
	cooling := thermo.DefaultThermostatConfig(versiontest.Of("1.7"))
	cooling.Features, cooling.CriticalFreezeProtection = tdef.FeatureCooling, new(true)
	earlier := thermo.DefaultThermostatConfig(versiontest.Profile())
	earlier.Features, earlier.CriticalFreezeProtection = tdef.FeatureHeating, new(true)
	for name, cfg := range map[string]thermo.ThermostatConfig{"without HEAT": cooling, "at an earlier version": earlier} {
		if _, err := thermo.NewThermostat(cfg); !errors.Is(err, thermo.ErrFeatures) {
			t.Errorf("%s: %v, want ErrFeatures", name, err)
		}
	}
}

// TestHoldDurationOfNothing: a hold of zero minutes is a value of Matter 1.6
// and below the bound of 1.7, for a controller and for the host.
func TestHoldDurationOfNothing(t *testing.T) {
	for line, refused := range map[string]bool{versiontest.Current: false, "1.7": true} {
		cfg := thermo.DefaultThermostatConfig(versiontest.Of(line))
		cfg.TemperatureSetpointHold = new(tdef.TemperatureSetpointHoldSetpointHoldOff)
		s, err := thermo.NewThermostat(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.MatterWrite(t.Context(), tdef.AttrTemperatureSetpointHoldDuration, uint16(0))
		if status := im.StatusOf(err); refused != (status == contract.StatusConstraintError) || !refused && err != nil {
			t.Errorf("Matter %s, a write of 0: %v", line, err)
		}
		err = s.SetAttributes(t.Context(), tdef.Patch{TemperatureSetpointHoldDuration: new(spec.ValueOf(uint16(0)))})
		if errors.Is(err, specserver.ErrInvalidValue) != refused || !refused && err != nil {
			t.Errorf("Matter %s, set to 0: %v", line, err)
		}
		if _, err := s.MatterWrite(t.Context(), tdef.AttrTemperatureSetpointHoldDuration, uint16(1)); err != nil {
			t.Errorf("Matter %s, a write of 1: %v", line, err)
		}
	}
}
