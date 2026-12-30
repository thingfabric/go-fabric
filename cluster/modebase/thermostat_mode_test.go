// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modebase_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/spec/thermostatmode"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

var thermostatModes = []modebase.ModeOption{
	{Label: "Off", Mode: 0, Tags: tags(modebase.ThermostatTagOff)},
	{Label: "Heat", Mode: 1, Tags: tags(modebase.ThermostatTagHeat)},
	{Label: "Heat by night", Mode: 2, Tags: tags(modebase.ThermostatTagHeat, modebase.TagNight)},
	{Label: "Cool", Mode: 3, Tags: tags(modebase.ThermostatTagCool)},
	// A manufacturer's tag of the value of a standard one is another tag.
	{Label: "House", Mode: 4, Tags: []modebase.ModeTag{mfg(0xFFF1, modebase.ThermostatTagEmergencyHeat), {Value: modebase.TagAuto}}},
}

func thermostatConfig(c modebase.ModeChanger, current uint8) modebase.Config {
	return modebase.Config{
		Version: versiontest.Of("1.7"), Changer: c, SupportedModes: thermostatModes, CurrentMode: current,
		Features:     modebase.Feature(thermostatmode.FeatureCoreModes),
		CoreModeTags: []uint16{modebase.ThermostatTagOff, modebase.ThermostatTagHeat, modebase.ThermostatTagCool},
	}
}

func currentMode(t *testing.T, s *modebase.Server) uint8 {
	t.Helper()
	v, ok := s.MatterRead(t.Context(), thermostatmode.AttrCurrentMode)
	mode, isMode := v.(uint8)
	if !ok || !isMode {
		t.Fatalf("CurrentMode = %v, %v", v, ok)
	}
	return mode
}

// TestThermostatModeByCoreTag: the tag chooses the mode, the host moves the
// device or refuses, and CurrentMode follows a change only.
func TestThermostatModeByCoreTag(t *testing.T) {
	const success = modebase.Status(thermostatmode.ModeChangeStatusSuccess)
	for _, c := range []struct {
		name    string
		current uint8
		tag     uint16
		answer  modebase.Status
		status  thermostatmode.ModeChangeStatus
		asked   []uint8
		after   uint8
	}{
		{"the first mode with the tag", 0, modebase.ThermostatTagHeat, success, thermostatmode.ModeChangeStatusSuccess, []uint8{1}, 1},
		{"the current one has it", 2, modebase.ThermostatTagHeat, success, thermostatmode.ModeChangeStatusSuccess, nil, 2},
		{"a tag of a mode, not a core one", 0, modebase.TagNight, success, thermostatmode.ModeChangeStatusUnsupportedMode, nil, 0},
		{"a tag of none", 0, modebase.TagQuick, success, thermostatmode.ModeChangeStatusUnsupportedMode, nil, 0},
		{"the host refuses", 0, modebase.ThermostatTagCool, modebase.Status(thermostatmode.ModeChangeStatusInvalidInMode), thermostatmode.ModeChangeStatusInvalidInMode, []uint8{3}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			host := &changer{status: c.answer}
			s, err := modebase.NewThermostatMode(thermostatConfig(host, c.current))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := s.MatterInvoke(t.Context(), thermostatmode.CmdChangeToModeByCoreTag, thermostatmode.ChangeToModeByCoreTagRequest{NewModeTag: c.tag})
			if err != nil {
				t.Fatal(err)
			}
			got, ok := resp.(thermostatmode.ChangeToModeResponse)
			if !ok || got.Status != c.status {
				t.Errorf("answer = %#v, want status %d", resp, c.status)
			}
			if !slices.Equal(host.asked, c.asked) {
				t.Errorf("the host was asked for %v, want %v", host.asked, c.asked)
			}
			if mode := currentMode(t, s); mode != c.after {
				t.Errorf("CurrentMode = %d, want %d", mode, c.after)
			}
		})
	}
}

// TestThermostatModeSurface: the core tags and their command come with the
// feature, ChangeToMode without it.
func TestThermostatModeSurface(t *testing.T) {
	s, err := modebase.NewThermostatMode(thermostatConfig(&changer{}, 0))
	if err != nil {
		t.Fatal(err)
	}
	v, ok := s.MatterRead(t.Context(), thermostatmode.AttrCoreModeTags)
	if want := []uint16{modebase.ThermostatTagOff, modebase.ThermostatTagHeat, modebase.ThermostatTagCool}; !ok || !reflect.DeepEqual(v, want) {
		t.Errorf("CoreModeTags = %v, %v, want %v", v, ok, want)
	}
	if _, err := s.MatterInvoke(t.Context(), thermostatmode.CmdChangeToMode, thermostatmode.ChangeToModeRequest{NewMode: 3}); err != nil || currentMode(t, s) != 3 {
		t.Errorf("ChangeToMode: %v, CurrentMode %d", err, currentMode(t, s))
	}

	plain := thermostatConfig(&changer{}, 0)
	plain.Features, plain.CoreModeTags = 0, nil
	if s, err = modebase.NewThermostatMode(plain); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.MatterRead(t.Context(), thermostatmode.AttrCoreModeTags); ok {
		t.Errorf("CoreModeTags without the feature = %v", v)
	}
	if slices.Contains(s.MatterDescribe().AcceptedCommands, thermostatmode.CmdChangeToModeByCoreTag) {
		t.Error("ChangeToModeByCoreTag is accepted without the feature")
	}
	if _, err := s.MatterInvoke(t.Context(), thermostatmode.CmdChangeToModeByCoreTag, thermostatmode.ChangeToModeByCoreTagRequest{}); im.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("ChangeToModeByCoreTag without the feature answers %v, want UNSUPPORTED_COMMAND", err)
	}
}

// TestThermostatModeConfig: what a host may state.
func TestThermostatModeConfig(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*modebase.Config)
		want error
	}{
		{"an earlier version", func(c *modebase.Config) { c.Version = versiontest.Profile() }, specserver.ErrNoDefinition},
		{"no tags", func(c *modebase.Config) { c.CoreModeTags = nil }, modebase.ErrCoreModeTags},
		{"17 tags", func(c *modebase.Config) { c.CoreModeTags = make([]uint16, 17) }, modebase.ErrCoreModeTags},
		{"a tag twice", func(c *modebase.Config) {
			c.CoreModeTags = []uint16{modebase.ThermostatTagHeat, modebase.ThermostatTagHeat}
		}, modebase.ErrCoreModeTags},
		{"a tag of no mode", func(c *modebase.Config) { c.CoreModeTags = []uint16{modebase.ThermostatTagEmergencyHeat} }, modebase.ErrCoreModeTags},
		{"tags without the feature", func(c *modebase.Config) { c.Features = 0 }, modebase.ErrCoreModeTags},
		{"no changer", func(c *modebase.Config) { c.Changer = nil }, modebase.ErrNoChanger},
	} {
		cfg := thermostatConfig(&changer{}, 0)
		c.set(&cfg)
		if _, err := modebase.NewThermostatMode(cfg); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

// TestThermostatModeSupportedModes: the modes are read as the cluster's own
// structs, a manufacturer's code beside its tag.
func TestThermostatModeSupportedModes(t *testing.T) {
	s, err := modebase.NewThermostatMode(thermostatConfig(&changer{}, 0))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := s.MatterRead(t.Context(), thermostatmode.AttrSupportedModes)
	modes, ok := v.([]thermostatmode.ModeOptionStruct)
	if !ok || len(modes) != len(thermostatModes) {
		t.Fatalf("SupportedModes = %#v, want the %d modes of the configuration", v, len(thermostatModes))
	}
	for i, m := range modes {
		want := thermostatModes[i]
		got := modebase.ModeOption{Label: m.Label, Mode: m.Mode}
		for _, tag := range m.ModeTags {
			got.Tags = append(got.Tags, modebase.ModeTag{MfgCode: tag.MfgCode, Value: uint16(tag.Value)})
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("mode %d = %+v, want %+v", i, got, want)
		}
	}
}

// TestThermostatModeByCoreTagRequestType: a payload that is not the command's
// request is INVALID_COMMAND, and the device is not asked.
func TestThermostatModeByCoreTagRequestType(t *testing.T) {
	host := &changer{}
	s, err := modebase.NewThermostatMode(thermostatConfig(host, 0))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.MatterInvoke(t.Context(), thermostatmode.CmdChangeToModeByCoreTag, thermostatmode.ChangeToModeRequest{NewMode: 1})
	if im.StatusOf(err) != contract.StatusInvalidCommand || len(host.asked) != 0 {
		t.Errorf("ChangeToMode's request answers %v, the host was asked for %v", err, host.asked)
	}
}
