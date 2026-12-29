// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tsuic "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// recordingSink records the controller writes the server hands over.
type recordingSink struct {
	writes map[datatype.AttributeID]any
	err    error
}

func (s *recordingSink) MatterWriteAttribute(_ context.Context, attrID datatype.AttributeID, value any) error {
	if s.err != nil {
		return s.err
	}
	if s.writes == nil {
		s.writes = map[datatype.AttributeID]any{}
	}
	s.writes[attrID] = value
	return nil
}

func newTSUIC(t *testing.T, cfg thermo.ThermostatUIConfig) *thermo.ThermostatUIServer {
	t.Helper()
	srv, err := thermo.NewThermostatUserInterfaceConfiguration(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestParityMatterJS_ThermostatUIServer holds both shapes of the server —
// with and without the optional ScheduleProgrammingVisibility — against
// the matter.js conformance of the definition (spectest.CheckServer), and
// pins the snapshot facts the server rests on: no features, the three
// attributes with their access, and the Thermostat device type offering
// the cluster.
func TestParityMatterJS_ThermostatUIServer(t *testing.T) {
	t.Parallel()
	spectest.CheckServer(t, newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile()}), tsuic.Definition(versiontest.Profile()), 0)
	denied := tsuic.ScheduleProgrammingVisibilityScheduleProgrammingDenied
	srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), ScheduleProgrammingVisibility: &denied})
	spectest.CheckServer(t, srv, tsuic.Definition(versiontest.Profile()), 0)
	if !srv.Serves(tsuic.AttrScheduleProgrammingVisibility) {
		t.Error("ScheduleProgrammingVisibility not served when configured")
	}

	js := paritytest.ClusterSnapshot(t, tsuic.ClusterID)
	if len(js.Features) != 0 {
		t.Errorf("features %+v", js.Features)
	}
	for name, access := range map[string]string{
		"TemperatureDisplayMode":        "RW VO",
		"KeypadLockout":                 "RW VM",
		"ScheduleProgrammingVisibility": "RW VM",
	} {
		if a := js.Attribute(t, name); a.Access != access {
			t.Errorf("%s access %q, want %q", name, a.Access, access)
		}
	}
	const thermostat = 0x0301
	if allowed, known := schema.DeviceTypeAllowsServerCluster(thermostat, tsuic.ClusterID); !allowed || !known {
		t.Error("Thermostat does not offer ThermostatUserInterfaceConfiguration")
	}
}

// TestThermostatUIInitialValues is matter.js's initialize
// (ThermostatUserInterfaceConfigurationServer.ts:16-33): Celsius unless
// the host says otherwise, and KeypadLockout NoLockout.
func TestThermostatUIInitialValues(t *testing.T) {
	t.Parallel()
	srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile()})
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrTemperatureDisplayMode); v != uint8(tsuic.TemperatureDisplayModeCelsius) {
		t.Errorf("TemperatureDisplayMode = %v, want Celsius", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout); v != uint8(tsuic.KeypadLockoutNoLockout) {
		t.Errorf("KeypadLockout = %v, want NoLockout", v)
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrScheduleProgrammingVisibility); ok {
		t.Error("ScheduleProgrammingVisibility read without being served")
	}
	f := tsuic.TemperatureDisplayModeFahrenheit
	srv = newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), TemperatureDisplayMode: &f})
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrTemperatureDisplayMode); v != uint8(tsuic.TemperatureDisplayModeFahrenheit) {
		t.Errorf("TemperatureDisplayMode = %v, want Fahrenheit", v)
	}
}

// TestThermostatUIDisplayModeFromUnitLocalization: with no configured
// TemperatureDisplayMode, the same endpoint's UnitLocalization decides it
// once, at construction — Fahrenheit when its TemperatureUnit is
// Fahrenheit, else Celsius; a configured mode wins. Mirrors matter.js
// `ThermostatUserInterfaceConfigurationServer`, whose `initialize` reads
// UnitLocalization (ThermostatUserInterfaceConfigurationServer.ts:15-34).
func TestThermostatUIDisplayModeFromUnitLocalization(t *testing.T) {
	t.Parallel()
	unit := func(u unitdef.TempUnitEnum) *specserver.Server {
		t.Helper()
		srv, err := core.NewUnitLocalization(core.UnitLocalizationConfig{
			Version:                   versiontest.Profile(),
			TemperatureUnit:           &u,
			SupportedTemperatureUnits: []unitdef.TempUnitEnum{unitdef.TempUnitFahrenheit, unitdef.TempUnitCelsius, unitdef.TempUnitKelvin},
		})
		if err != nil {
			t.Fatalf("NewUnitLocalization: %v", err)
		}
		return srv
	}
	celsius := tsuic.TemperatureDisplayModeCelsius
	cases := []struct {
		name string
		cfg  thermo.ThermostatUIConfig
		want tsuic.TemperatureDisplayModeEnum
	}{
		{"no UnitLocalization", thermo.ThermostatUIConfig{Version: versiontest.Profile()}, tsuic.TemperatureDisplayModeCelsius},
		{"UnitLocalization Fahrenheit", thermo.ThermostatUIConfig{Version: versiontest.Profile(), UnitLocalization: unit(unitdef.TempUnitFahrenheit)}, tsuic.TemperatureDisplayModeFahrenheit},
		{"UnitLocalization Celsius", thermo.ThermostatUIConfig{Version: versiontest.Profile(), UnitLocalization: unit(unitdef.TempUnitCelsius)}, tsuic.TemperatureDisplayModeCelsius},
		{"UnitLocalization Kelvin", thermo.ThermostatUIConfig{Version: versiontest.Profile(), UnitLocalization: unit(unitdef.TempUnitKelvin)}, tsuic.TemperatureDisplayModeCelsius},
		{"configured mode wins", thermo.ThermostatUIConfig{Version: versiontest.Profile(), TemperatureDisplayMode: &celsius, UnitLocalization: unit(unitdef.TempUnitFahrenheit)}, tsuic.TemperatureDisplayModeCelsius},
	}
	for _, tc := range cases {
		srv := newTSUIC(t, tc.cfg)
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrTemperatureDisplayMode); v != uint8(tc.want) {
			t.Errorf("%s: TemperatureDisplayMode = %v, want %d", tc.name, v, tc.want)
		}
	}

	// Once, at construction: a later change of the unit leaves the
	// display mode alone.
	ul := unit(unitdef.TempUnitCelsius)
	srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), UnitLocalization: ul})
	if err := ul.Set(context.Background(), unitdef.AttrTemperatureUnit, unitdef.TempUnitFahrenheit); err != nil {
		t.Fatalf("Set TemperatureUnit: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrTemperatureDisplayMode); v != uint8(tsuic.TemperatureDisplayModeCelsius) {
		t.Errorf("TemperatureDisplayMode followed a later unit change: %v", v)
	}
}

// TestThermostatUIWrites holds the controller writes to the definition: a
// defined value is stored and handed to the sink, an undefined one is
// CONSTRAINT_ERROR, and a sink error refuses the write.
func TestThermostatUIWrites(t *testing.T) {
	t.Parallel()
	sink := &recordingSink{}
	srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), Sink: sink})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tsuic.AttrKeypadLockout, uint64(tsuic.KeypadLockoutLockout3)); err != nil {
		t.Fatalf("KeypadLockout write: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrKeypadLockout); v != uint8(tsuic.KeypadLockoutLockout3) {
		t.Errorf("KeypadLockout = %v after the write", v)
	}
	if sink.writes[tsuic.AttrKeypadLockout] != uint8(tsuic.KeypadLockoutLockout3) {
		t.Errorf("sink saw %v", sink.writes)
	}
	_, err := srv.MatterWrite(ctx, tsuic.AttrTemperatureDisplayMode, uint64(2))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("TemperatureDisplayMode 2: %v, want CONSTRAINT_ERROR", err)
	}
	sink.err = errors.New("refused")
	if _, err := srv.MatterWrite(ctx, tsuic.AttrTemperatureDisplayMode, uint64(1)); err == nil {
		t.Error("a sink error did not refuse the write")
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsuic.AttrTemperatureDisplayMode); v != uint8(tsuic.TemperatureDisplayModeCelsius) {
		t.Errorf("TemperatureDisplayMode = %v after a refused write", v)
	}
}

// TestThermostatUIRefusesAnUndefinedInitialValue holds the host's initial
// values to the model.
func TestThermostatUIRefusesAnUndefinedInitialValue(t *testing.T) {
	t.Parallel()
	bad := tsuic.TemperatureDisplayModeEnum(7)
	if _, err := thermo.NewThermostatUserInterfaceConfiguration(thermo.ThermostatUIConfig{Version: versiontest.Profile(), TemperatureDisplayMode: &bad}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("TemperatureDisplayMode 7: %v, want ErrInvalidValue", err)
	}
}

// flakySettings is a SettingStore whose saves fail while fail is set.
type flakySettings struct {
	values map[string]string
	fail   bool
}

func (f *flakySettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	value, ok = f.values[key.Name()]
	return value, ok, nil
}

func (f *flakySettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	if f.fail {
		return errors.New("settings unavailable")
	}
	f.values[key.Name()] = value
	return nil
}

// TestThermostatUISetKeepsKeypadLockoutWhenTheSaveFails: the host's
// KeypadLockout is saved before it is stored, as a controller's write is,
// so a failed save refuses the call and the served value stays the saved
// one.
func TestThermostatUISetKeepsKeypadLockoutWhenTheSaveFails(t *testing.T) {
	t.Parallel()
	settings := &flakySettings{values: map[string]string{}}
	srv := newTSUIC(t, thermo.ThermostatUIConfig{Version: versiontest.Profile(), Settings: settings})
	settings.fail = true
	if err := srv.Set(context.Background(), tsuic.AttrKeypadLockout, tsuic.KeypadLockoutLockout1); err == nil {
		t.Fatal("a KeypadLockout whose save failed was accepted")
	}
	if v, _ := srv.Value(tsuic.AttrKeypadLockout); v != any(uint8(tsuic.KeypadLockoutNoLockout)) {
		t.Errorf("KeypadLockout reads %v after the failed save, want NoLockout", v)
	}
	settings.fail = false
	// A call the store refuses for another value puts the saved one back.
	if err := srv.SetAttributes(context.Background(), specbase.Values{tsuic.AttrKeypadLockout: tsuic.KeypadLockoutLockout1, tsuic.AttrTemperatureDisplayMode: uint8(9)}); err == nil {
		t.Fatal("an undefined TemperatureDisplayMode was accepted")
	}
	if got := settings.values[thermo.DefaultKeypadLockoutSetting]; got != "0" {
		t.Errorf("Settings hold KeypadLockout %q after the refused call, want 0", got)
	}
}
