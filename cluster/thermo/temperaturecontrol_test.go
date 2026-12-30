// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// setter is a host device: it records what SetTemperature asked for.
type setter struct {
	targets []int16
	levels  []uint8
	err     error
}

func (s *setter) SetTemperature(_ context.Context, target *int16, level *uint8) error {
	if s.err != nil {
		return s.err
	}
	if target != nil {
		s.targets = append(s.targets, *target)
	}
	if level != nil {
		s.levels = append(s.levels, *level)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

func numberConfig(s *setter) thermo.TemperatureControlConfig {
	return thermo.TemperatureControlConfig{
		Version:  versiontest.Profile(),
		Features: tc.FeatureTemperatureNumber | tc.FeatureTemperatureStep,
		Setter:   s, MinTemperature: -2000, MaxTemperature: 500, Step: 100, TemperatureSetpoint: -1800,
	}
}

func levelConfig(s *setter) thermo.TemperatureControlConfig {
	return thermo.TemperatureControlConfig{
		Version:  versiontest.Profile(),
		Features: tc.FeatureTemperatureLevel, Setter: s,
		SupportedTemperatureLevels: []string{"Cold", "Colder", "Coldest"}, SelectedTemperatureLevel: 1,
	}
}

func newTC(t *testing.T, cfg thermo.TemperatureControlConfig) *thermo.TemperatureControlServer {
	t.Helper()
	srv, err := thermo.NewTemperatureControl(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func statusOf(err error) contract.Status {
	var sce im.StatusCodeError
	if errors.As(err, &sce) {
		return sce.MatterStatusCode()
	}
	return 0xFF
}

func TestTemperatureControlConstruction(t *testing.T) {
	t.Parallel()
	s := &setter{}
	mod := func(base thermo.TemperatureControlConfig, f func(*thermo.TemperatureControlConfig)) thermo.TemperatureControlConfig {
		f(&base)
		return base
	}
	cases := []struct {
		name string
		cfg  thermo.TemperatureControlConfig
		want error
	}{
		{"no setter", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.Setter = nil }), thermo.ErrNoTemperatureSetter},
		{"no feature", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.Features = 0 }), nil},
		{"TN and TL", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.Features |= tc.FeatureTemperatureLevel }), nil},
		{"STEP without TN", mod(levelConfig(s), func(c *thermo.TemperatureControlConfig) { c.Features |= tc.FeatureTemperatureStep }), nil},
		{"Min not below Max", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.MinTemperature = c.MaxTemperature }), thermo.ErrTemperatureControlValue},
		{"Step zero", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.Step = 0 }), thermo.ErrTemperatureControlValue},
		{"Step above range", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.Step = 2501 }), thermo.ErrTemperatureControlValue},
		{"setpoint below Min", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.TemperatureSetpoint = -2100 }), thermo.ErrTemperatureControlValue},
		{"setpoint off step", mod(numberConfig(s), func(c *thermo.TemperatureControlConfig) { c.TemperatureSetpoint = -1850 }), thermo.ErrTemperatureControlValue},
		{"33 levels", mod(levelConfig(s), func(c *thermo.TemperatureControlConfig) { c.SupportedTemperatureLevels = make([]string, 33) }), thermo.ErrTemperatureControlValue},
		{"long level", mod(levelConfig(s), func(c *thermo.TemperatureControlConfig) {
			c.SupportedTemperatureLevels = []string{strings.Repeat("x", 17)}
			c.SelectedTemperatureLevel = 0
		}), thermo.ErrTemperatureControlValue},
		{"selected level past the list", mod(levelConfig(s), func(c *thermo.TemperatureControlConfig) { c.SelectedTemperatureLevel = 3 }), thermo.ErrTemperatureControlValue},
	}
	for _, c := range cases {
		_, err := thermo.NewTemperatureControl(c.cfg)
		switch {
		case c.want == nil && err == nil:
			t.Errorf("%s: accepted", c.name) // a feature selection error has no sentinel here
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	// Without STEP any setpoint within Min..Max is fine.
	cfg := numberConfig(s)
	cfg.Features, cfg.Step, cfg.TemperatureSetpoint = tc.FeatureTemperatureNumber, 0, -1850
	newTC(t, cfg)
}

func TestTemperatureControlReadsAndLists(t *testing.T) {
	t.Parallel()
	num := newTC(t, numberConfig(&setter{}))
	if num.MatterDescribe().ID != tc.ClusterID || num.Revision() != tc.Definition(versiontest.Profile()).Revision || num.MatterDataVersion() == 0 {
		t.Errorf("identity")
	}
	if !slices.Equal(num.MatterDescribe().Attributes[:4], []datatype.AttributeID{tc.AttrTemperatureSetpoint, tc.AttrMinTemperature, tc.AttrMaxTemperature, tc.AttrStep}) {
		t.Errorf("TN attributes %v", num.MatterDescribe().Attributes)
	}
	for attr, want := range map[datatype.AttributeID]any{
		tc.AttrTemperatureSetpoint: int16(-1800), tc.AttrMinTemperature: int16(-2000), tc.AttrMaxTemperature: int16(500), tc.AttrStep: int16(100),
		spec.AttrFeatureMap: uint32(tc.FeatureTemperatureNumber | tc.FeatureTemperatureStep),
	} {
		if v, ok := num.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); !ok || v != want {
			t.Errorf("read 0x%04X = %v, want %v", attr, v, want)
		}
	}
	if _, ok := num.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrSelectedTemperatureLevel); ok {
		t.Error("TN server serves SelectedTemperatureLevel")
	}
	lvl := newTC(t, levelConfig(&setter{}))
	if v, _ := lvl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrSelectedTemperatureLevel); v != uint8(1) {
		t.Errorf("SelectedTemperatureLevel %v", v)
	}
	if v, _ := lvl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrSupportedTemperatureLevels); !slices.Equal(v.([]string), []string{"Cold", "Colder", "Coldest"}) {
		t.Errorf("SupportedTemperatureLevels %v", v)
	}
	if _, ok := lvl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); ok {
		t.Error("TL server serves TemperatureSetpoint")
	}
	if _, err := num.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint, int64(0)); statusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("setpoint write: %v", err)
	}
}

func TestTemperatureControlSetTemperature(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	s := &setter{}
	num := newTC(t, numberConfig(s))
	var notes [][]datatype.AttributeID
	num.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; notes = append(notes, ids) })
	for _, c := range []struct {
		name string
		req  any
		want contract.Status
	}{
		{"below Min", tc.SetTemperatureRequest{TargetTemperature: ptr[int16](-2100)}, contract.StatusConstraintError},
		{"above Max", tc.SetTemperatureRequest{TargetTemperature: ptr[int16](600)}, contract.StatusConstraintError},
		{"off step", tc.SetTemperatureRequest{TargetTemperature: ptr[int16](-1950)}, contract.StatusConstraintError},
		{"no target", tc.SetTemperatureRequest{}, contract.StatusInvalidCommand},
		{"untyped fields", map[uint8]any{0: int64(0)}, contract.StatusInvalidCommand},
	} {
		if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, c.req); statusOf(err) != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if len(s.targets) != 0 || len(notes) != 0 {
		t.Errorf("refused requests reached the device: %v", s.targets)
	}
	if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr[int16](-1900)}); err != nil {
		t.Fatal(err)
	}
	if v, _ := num.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); v != int16(-1900) || !slices.Equal(s.targets, []int16{-1900}) || len(notes) != 1 {
		t.Errorf("setpoint %v, asked %v, notes %v", v, s.targets, notes)
	}
	// Max is on a step from Min here; the bounds themselves are inside.
	for _, edge := range []int16{-2000, 500} {
		if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr(edge)}); err != nil {
			t.Errorf("edge %d: %v", edge, err)
		}
	}
	// The TL field on a TN server is ignored, as chip's
	// HandleSetTemperature ignores it; the device never sees it.
	if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr[int16](-1900), TargetTemperatureLevel: ptr[uint8](9)}); err != nil || len(s.levels) != 0 {
		t.Errorf("TN with a level field: %v, levels asked %v", err, s.levels)
	}
	// The device refusing the change now: INVALID_IN_STATE, nothing moves.
	s.err = fmt.Errorf("running: %w", thermo.ErrTemperatureRefused)
	if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr[int16](0)}); statusOf(err) != contract.StatusInvalidInState {
		t.Errorf("refused change: %v", err)
	}
	if v, _ := num.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); v != int16(-1900) {
		t.Errorf("setpoint moved on a refused change: %v", v)
	}
	s.err = errors.New("offline")
	if _, err := num.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr[int16](0)}); err == nil || statusOf(err) != 0xFF {
		t.Errorf("device error: %v", err)
	}
	if v, _ := num.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrTemperatureSetpoint); v != int16(-1900) {
		t.Errorf("setpoint moved on a device error: %v", v)
	}
	if _, err := num.MatterInvoke(ctx, 0x01, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v", err)
	}

	ls := &setter{}
	lvl := newTC(t, levelConfig(ls))
	for _, c := range []struct {
		name string
		req  tc.SetTemperatureRequest
		want contract.Status
	}{
		{"level past the list", tc.SetTemperatureRequest{TargetTemperatureLevel: ptr[uint8](3)}, contract.StatusConstraintError},
		{"no level", tc.SetTemperatureRequest{}, contract.StatusInvalidCommand},
	} {
		if _, err := lvl.MatterInvoke(ctx, tc.CmdSetTemperature, c.req); statusOf(err) != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// The TN field on a TL server is ignored.
	if _, err := lvl.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: ptr[int16](-30000), TargetTemperatureLevel: ptr[uint8](2)}); err != nil {
		t.Fatal(err)
	}
	if v, _ := lvl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.AttrSelectedTemperatureLevel); v != uint8(2) || !slices.Equal(ls.levels, []uint8{2}) || len(ls.targets) != 0 {
		t.Errorf("level %v, asked %v, targets %v", v, ls.levels, ls.targets)
	}
	ls.err = thermo.ErrTemperatureRefused
	if _, err := lvl.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperatureLevel: ptr[uint8](0)}); statusOf(err) != contract.StatusInvalidInState {
		t.Errorf("refused level change: %v", err)
	}
}

func TestTemperatureControlHostSetters(t *testing.T) {
	t.Parallel()
	num := newTC(t, numberConfig(&setter{}))
	before := num.MatterDataVersion()
	if err := num.SetTemperatureSetpoint(context.Background(), -1800); err != nil || num.MatterDataVersion() != before {
		t.Errorf("same setpoint: %v", err)
	}
	if err := num.SetTemperatureSetpoint(context.Background(), -1700); err != nil || num.MatterDataVersion() == before {
		t.Errorf("new setpoint: %v", err)
	}
	if err := num.SetTemperatureSetpoint(context.Background(), -1750); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("off-step setpoint: %v", err)
	}
	if err := num.SetSelectedTemperatureLevel(context.Background(), 0); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("level on TN: %v", err)
	}
	lvl := newTC(t, levelConfig(&setter{}))
	if err := lvl.SetSelectedTemperatureLevel(context.Background(), 0); err != nil {
		t.Errorf("level 0: %v", err)
	}
	if err := lvl.SetSelectedTemperatureLevel(context.Background(), 5); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("level 5: %v", err)
	}
	if err := lvl.SetTemperatureSetpoint(context.Background(), 0); !errors.Is(err, thermo.ErrTemperatureControlValue) {
		t.Errorf("setpoint on TL: %v", err)
	}
}

// TestParityMatterJS_TemperatureControl holds the server to the snapshot:
// name, revision, feature bits, the attribute list per feature selection
// against each attribute's conformance, and the command.
func TestParityMatterJS_TemperatureControl(t *testing.T) {
	t.Parallel()
	js := paritytest.ClusterSnapshot(t, tc.ClusterID)
	num := newTC(t, numberConfig(&setter{}))
	if js.Name != "TemperatureControl" || js.Revision != num.Revision() {
		t.Errorf("matter.js %s rev %d, server rev %d", js.Name, js.Revision, num.Revision())
	}
	bits := map[string]uint32{
		"TN": uint32(tc.FeatureTemperatureNumber), "TL": uint32(tc.FeatureTemperatureLevel),
		"STEP": uint32(tc.FeatureTemperatureStep),
	}
	for _, f := range js.Features {
		if bits[f.Name] != 1<<f.Bit {
			t.Errorf("feature %s bit %d", f.Name, f.Bit)
		}
	}
	for _, sel := range []struct {
		srv      *thermo.TemperatureControlServer
		features map[string]bool
	}{
		{num, map[string]bool{"TN": true, "STEP": true}},
		{newTC(t, levelConfig(&setter{})), map[string]bool{"TL": true}},
	} {
		for _, a := range js.Attributes {
			if a.ID >= 0xFFF0 {
				continue
			}
			required, allowed := paritytest.Conformance(t, a.Conformance, sel.features)
			has := slices.Contains(sel.srv.MatterDescribe().Attributes, datatype.AttributeID(a.ID))
			if required && !has || has && !allowed {
				t.Errorf("%v: %s (%q) served=%v", sel.features, a.Name, a.Conformance, has)
			}
		}
		cmd := js.Command(t, "SetTemperature")
		if !slices.Equal(sel.srv.MatterDescribe().AcceptedCommands, []datatype.CommandID{datatype.CommandID(cmd.ID)}) || len(sel.srv.MatterDescribe().GeneratedCommands) != 0 {
			t.Errorf("%v command lists", sel.features)
		}
	}
}
