// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPresetWriteRules holds the remaining rules of matter.js
// #validatePresetWriteRequest (ThermostatServer.ts:1834-1960 at 2fc8945be),
// #normalizePresets (ThermostatServer.ts:1985-2009) and
// #validatePresetCommit (ThermostatServer.ts:2016-2064) to their statuses,
// on local writes; the texts of the refusals are this module's own.
func TestPresetWriteRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	builtIn := newPreset(withHandle([]byte{7}), func(p *tdef.PresetStruct) { p.BuiltIn = spec.ValueOf(true) })
	cfg := thermostatConfig(5, []tdef.PresetStruct{builtIn})
	cfg.PresetTypes = []tdef.PresetTypeStruct{
		{PresetScenario: tdef.PresetScenarioOccupied, NumberOfPresets: 5, PresetTypeFeatures: tdef.PresetTypeFeaturesSupportsNames},
		{PresetScenario: tdef.PresetScenarioSleep, NumberOfPresets: 1, PresetTypeFeatures: tdef.PresetTypeFeaturesSupportsNames},
	}
	stored := builtIn // normalisation leaves a preset with a handle and a BuiltIn as it is
	sleep := func(p *tdef.PresetStruct) { p.PresetScenario = tdef.PresetScenarioSleep }
	noCool := func(p *tdef.PresetStruct) { p.CoolingSetpoint = nil }
	noHeat := func(p *tdef.PresetStruct) { p.HeatingSetpoint = nil }
	hot := func(p *tdef.PresetStruct) { c := int16(3300); p.CoolingSetpoint = &c }
	nullBuiltIn := func(p *tdef.PresetStruct) { p.BuiltIn = spec.NullOf[bool]() }
	for name, c := range map[string]struct {
		presets []tdef.PresetStruct
		status  contract.Status
		text    string
	}{
		"a handle twice":        {[]tdef.PresetStruct{stored, stored}, contract.StatusConstraintError, "Duplicate presetHandle 07"},
		"a built-in changed":    {[]tdef.PresetStruct{newPreset(withHandle([]byte{7}))}, contract.StatusConstraintError, "BuiltIn of preset 07 is not the stored one"},
		"a new built-in":        {[]tdef.PresetStruct{stored, newPreset(func(p *tdef.PresetStruct) { p.BuiltIn = spec.ValueOf(true) })}, contract.StatusConstraintError, "a new preset with BuiltIn true"},
		"a name twice":          {[]tdef.PresetStruct{stored, newPreset(withName("a")), newPreset(withName("a"))}, contract.StatusConstraintError, `Duplicate preset name "a" for scenario Occupied`},
		"a type's count":        {[]tdef.PresetStruct{stored, newPreset(sleep), newPreset(sleep, withName("b"))}, contract.StatusResourceExhausted, "2 presets of scenario Sleep, its limit is 1"},
		"no cooling setpoint":   {[]tdef.PresetStruct{stored, newPreset(noCool, withName("c"))}, contract.StatusConstraintError, "without CoolingSetpoint"},
		"no heating setpoint":   {[]tdef.PresetStruct{stored, newPreset(noHeat, withName("h"))}, contract.StatusConstraintError, "without HeatingSetpoint"},
		"cooling out of bounds": {[]tdef.PresetStruct{stored, newPreset(hot, withName("t"))}, contract.StatusConstraintError, "CoolingSetpoint 3300 of a preset of scenario Occupied outside [1600, 3200]"},
		"the built-in removed":  {[]tdef.PresetStruct{newPreset()}, contract.StatusConstraintError, "the built-in preset 07 is missing"},
		"an undefined scenario": {[]tdef.PresetStruct{stored, newPreset(func(p *tdef.PresetStruct) { p.PresetScenario = 9 })}, contract.StatusConstraintError, "No PresetType defined for scenario 9"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantStatusCode(t, mustNew(t, cfg).SetPresets(ctx, c.presets), c.status, c.text)
		})
	}
	// A null BuiltIn keeps the stored preset's.
	srv := mustNew(t, cfg)
	kept := stored
	nullBuiltIn(&kept)
	if err := srv.SetPresets(ctx, []tdef.PresetStruct{kept, newPreset(nullBuiltIn, withName("n"))}); err != nil {
		t.Fatal(err)
	}
	got := srv.Presets()
	if len(got) != 2 || !got[0].BuiltIn.Value || got[1].BuiltIn.Null || got[1].BuiltIn.Value {
		t.Errorf("presets %+v: want the stored BuiltIn kept and the new one false", got)
	}
}

// TestPresetAPIsWithoutTheirFeature: the preset and occupancy APIs of a
// server without PRES / OCC refuse, and the payloads they cannot read are
// INVALID_COMMAND.
func TestPresetAPIsWithoutTheirFeature(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plain := mustNew(t, thermo.DefaultThermostatConfig(versiontest.Profile()))
	wantStatusCode(t, plain.SetPresets(ctx, nil), contract.StatusUnsupportedAttribute, "")
	wantStatusCode(t, plain.SetActivePresetHandle(ctx, nil), contract.StatusUnsupportedAttribute, "")
	if err := plain.SetOccupied(context.Background(), false); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("SetOccupied without OCC: %v, want ErrNotServed", err)
	}
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupancy); ok {
		t.Error("Occupancy served without OCC")
	}

	srv := mustNew(t, thermostatConfig(5, []tdef.PresetStruct{}))
	if err := srv.SetActivePresetHandle(ctx, make([]byte, 17)); err == nil {
		t.Error("a 17-byte ActivePresetHandle accepted")
	}
	if err := srv.SetActivePresetHandle(ctx, nil); err != nil {
		t.Errorf("an unchanged null handle: %v", err)
	}
	for _, fields := range []any{nil, (*tdef.SetActivePresetRequestRequest)(nil), map[string]any{}} {
		_, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdSetActivePresetRequest, fields)
		wantStatusCode(t, err, contract.StatusInvalidCommand, "")
	}
	r := &tdef.SetActivePresetRequestRequest{PresetHandle: spec.NullOf[[]byte]()}
	if _, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdSetActivePresetRequest, r); err != nil {
		t.Errorf("SetActivePresetRequest(*null): %v", err)
	}
	for _, fields := range []any{nil, (*tdef.AtomicRequestRequest)(nil)} {
		_, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdAtomicRequest, fields)
		wantStatusCode(t, err, contract.StatusInvalidCommand, "")
	}
	if _, err := srv.MatterInvoke(remoteCtx(1, 5), tdef.CmdAtomicRequest, &tdef.AtomicRequestRequest{RequestType: rollbackWrite, AttributeRequests: []datatype.AttributeID{presetsAttribute}}); specserver.StatusOf(err) != contract.StatusInvalidInState {
		t.Errorf("a RollbackWrite without a BeginWrite: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidInState)
	}
	if _, err := srv.MatterWrite(remoteCtx(1, 5), presetsAttribute, "not a list"); err == nil {
		t.Error("a Presets write of a string accepted")
	}
	if _, err := thermo.DecodePresets(versiontest.Profile(), []byte{0xFF}); err == nil {
		t.Error("DecodePresets of garbage succeeded")
	}
}

// TestSetAbsoluteSetpointLimit: the device's own change of an absolute
// limit is stored and announced when the user limits stay within it.
func TestSetAbsoluteSetpointLimit(t *testing.T) {
	t.Parallel()
	srv := mustNew(t, thermo.DefaultThermostatConfig(versiontest.Profile()))
	changes := recordThermostatChanges(srv)
	if err := srv.SetAbsoluteSetpointLimit(context.Background(), tdef.AttrOccupiedHeatingSetpoint, 1); err == nil {
		t.Error("a setpoint taken for an absolute limit")
	}
	for attr, v := range map[datatype.AttributeID]int16{
		tdef.AttrAbsMinHeatSetpointLimit: 600, tdef.AttrAbsMaxHeatSetpointLimit: 3100,
		tdef.AttrAbsMinCoolSetpointLimit: 1500, tdef.AttrAbsMaxCoolSetpointLimit: 3300,
	} {
		if err := srv.SetAbsoluteSetpointLimit(context.Background(), attr, v); err != nil {
			t.Fatalf("0x%04X = %d: %v", attr, v, err)
		}
		if got := readInt16(t, srv, attr); got != v {
			t.Errorf("0x%04X = %d, want %d", attr, got, v)
		}
		if changes.count(attr) != 1 {
			t.Errorf("0x%04X announced %d times, want 1", attr, changes.count(attr))
		}
	}
	wantStatusCode(t, srv.SetAbsoluteSetpointLimit(context.Background(), tdef.AttrAbsMaxHeatSetpointLimit, 2000), contract.StatusConstraintError,
		"maxHeatSetpointLimit 3000 above absMaxHeatSetpointLimit 2000")
	heat := mustNew(t, thermo.ThermostatConfig{Version: versiontest.Profile(), Features: tdef.FeatureHeating, AbsMinHeatSetpointLimit: 700, AbsMaxHeatSetpointLimit: 3000, InitialHeatingSetpoint: 2000})
	wantStatusCode(t, heat.SetAbsoluteSetpointLimit(context.Background(), tdef.AttrAbsMinCoolSetpointLimit, 1600), contract.StatusUnsupportedAttribute, "")
	// min > max of the user limits cannot arise from an absolute limit
	// change alone; an absolute minimum above the maximum is refused by the
	// user-limit order.
	wantStatusCode(t, heat.SetAbsoluteSetpointLimit(context.Background(), tdef.AttrAbsMinHeatSetpointLimit, 900), contract.StatusConstraintError,
		"absMinHeatSetpointLimit 900 above minHeatSetpointLimit 700")
}

// sinkRecorder records the Sink's setpoint calls; err refuses them.
type sinkRecorder struct {
	calls []uint32
	err   error
}

func (s *sinkRecorder) SetSystemMode(context.Context, tdef.SystemModeEnum) error { return s.err }

func (s *sinkRecorder) SetSetpoint(_ context.Context, attrID datatype.AttributeID, _ int16, companions []tdef.SetpointChange) error {
	s.calls = append(s.calls, uint32(attrID))
	for _, c := range companions {
		s.calls = append(s.calls, uint32(c.AttrID))
	}
	return s.err
}

func (s *sinkRecorder) SetTemperatureSetpointHold(context.Context, tdef.TemperatureSetpointHoldEnum) error {
	s.calls = append(s.calls, uint32(tdef.AttrTemperatureSetpointHold))
	return s.err
}

// TestSetActivePresetRequestGoesThroughTheSink: the preset's setpoints
// reach the Sink in one call, heating first; a refusal stores nothing and
// leaves the preset inactive.
func TestSetActivePresetRequestGoesThroughTheSink(t *testing.T) {
	t.Parallel()
	sink := &sinkRecorder{}
	cfg := thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2200, 2700)})
	cfg.Sink = sink
	srv := mustNew(t, cfg)
	if err := activate(t, srv, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if len(sink.calls) != 2 || datatype.AttributeID(sink.calls[0]) != tdef.AttrOccupiedHeatingSetpoint || datatype.AttributeID(sink.calls[1]) != tdef.AttrOccupiedCoolingSetpoint {
		t.Errorf("Sink calls %v, want heating then cooling", sink.calls)
	}
	if err := activate(t, srv, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(remoteCtx(1, 5), tdef.AttrOccupiedHeatingSetpoint, int16(2000)); err != nil {
		t.Fatal(err)
	}
	sink.err = errors.New("the device refuses")
	if err := activate(t, srv, []byte{1}); err == nil {
		t.Fatal("a refused preset activated")
	}
	if srv.ActivePresetHandle() != nil || readInt16(t, srv, tdef.AttrOccupiedHeatingSetpoint) != 2000 {
		t.Error("a refused activation changed the state")
	}
}

// memorySettings is a SettingStore in memory; fail refuses saves.
type memorySettings struct {
	values map[string]string
	fail   error
}

func (m *memorySettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	value, ok = m.values[key.Name()]
	return value, ok, nil
}

func (m *memorySettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	if m.fail != nil {
		return m.fail
	}
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[key.Name()] = value
	return nil
}

// TestKeypadLockoutPersistsAControllersWrite: a controller's write is saved
// under the setting key before it is stored; a failed save refuses it.
func TestKeypadLockoutPersistsAControllersWrite(t *testing.T) {
	t.Parallel()
	settings := &memorySettings{}
	srv, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings, SettingKey: "ui.1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout, uint8(3)); err != nil {
		t.Fatal(err)
	}
	if settings.values["ui.1"] != "3" {
		t.Errorf("saved %q, want 3", settings.values["ui.1"])
	}
	settings.fail = errors.New("disk full")
	wantStatusCode(t, func() error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout, uint8(4))
		return err
	}(), contract.StatusFailure, "")
	if err := srv.Set(context.Background(), tsuic.AttrKeypadLockout, tsuic.KeypadLockoutLockout4); err == nil {
		t.Error("a local change the settings refused reported no error")
	}
	if err := srv.Set(context.Background(), tsuic.AttrKeypadLockout, uint8(99)); err == nil {
		t.Error("an undefined KeypadLockout accepted")
	}
	settings.values["ui.1"] = "x"
	if _, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings, SettingKey: "ui.1"}); err == nil {
		t.Error("a stored KeypadLockout that is not a number accepted")
	}
}
