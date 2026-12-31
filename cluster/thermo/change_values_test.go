// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	tc "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// TestAListenerMayCommandTheServer: a change of a write, a command or a followed
// suggestion is told once its place in the command queue is free, so a listener
// writes the server from where it hears it.
func TestAListenerMayCommandTheServer(t *testing.T) {
	t.Parallel()
	clk := newSuggestClock()
	srv := newTSUGGEST(t, tsuggestConfig(clk))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	calibration := int64(0)
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, tdef.AttrLocalTemperatureCalibration) {
			return
		}
		calibration++
		if _, err := srv.MatterWrite(ctx, tdef.AttrLocalTemperatureCalibration, calibration); err != nil {
			t.Error(err)
		}
	})
	for _, act := range []struct {
		name string
		do   func() error
	}{
		{"a write", func() error {
			_, err := srv.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int64(2150))
			return err
		}},
		{"a command", func() error {
			_, err := srv.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5})
			return err
		}},
		{"a suggestion", func() error {
			_, err := addSuggestion(srv, handleB, nil, 30)
			return err
		}},
		{"a host set", func() error {
			return srv.SetAttributes(ctx, specbase.Values{tdef.AttrActivePresetHandle: handleA, tdef.AttrOccupiedHeatingSetpoint: int16(1900)})
		}},
	} {
		before := calibration
		within(t, act.name, func() {
			if err := act.do(); err != nil {
				t.Errorf("%s: %v", act.name, err)
			}
		})
		if calibration == before {
			t.Errorf("%s: no change was told", act.name)
		}
	}
}

// eventIDs is an event emitter that hears the ids.
type eventIDs func(id datatype.EventID)

func (f eventIDs) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, _ any, _ contract.EventPriority) {
	f(id)
}

// TestTheEventFollowsItsChange: the event of a change goes out behind the
// change, for a setpoint, too, and a preset it ends is told after it.
func TestTheEventFollowsItsChange(t *testing.T) {
	t.Parallel()
	cfg := thermostatConfig(5, []tdef.PresetStruct{setpointPreset(1, 2000, 2600)})
	cfg.Features |= tdef.FeatureEvents
	cfg.ActivePresetHandle = []byte{1}
	srv := mustNew(t, cfg)
	srv.SetEndpoint(1)
	var told []any
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { told = append(told, c.Attributes) })
	srv.SetMatterEventEmitter(eventIDs(func(id datatype.EventID) { told = append(told, id) }))
	if err := srv.SetOccupiedHeatingSetpoint(context.Background(), 2100); err != nil {
		t.Fatal(err)
	}
	want := []any{
		[]datatype.AttributeID{tdef.AttrOccupiedHeatingSetpoint},
		tdef.EventSetpointChange,
		[]datatype.AttributeID{tdef.AttrActivePresetHandle},
		tdef.EventActivePresetChange,
	}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("told %v, want %v", told, want)
	}
}

// TestTheCurrentSuggestionChangesFromTheOneTold: a set that takes the current
// suggestion off the list is one change of the list, and the re-evaluation tells
// the current one from the entry that was told, not from the null between.
func TestTheCurrentSuggestionChangesFromTheOneTold(t *testing.T) {
	t.Parallel()
	clk := newSuggestClock()
	srv := newTSUGGEST(t, tsuggestConfig(clk))
	if _, err := addSuggestion(srv, handleB, nil, 30); err != nil {
		t.Fatal(err)
	}
	first, _ := readCurrent(t, srv)
	var changes []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c) })
	next := tdef.ThermostatSuggestionStruct{UniqueId: first.UniqueId, PresetHandle: handleA, EffectiveTime: clk.epoch(), ExpirationTime: clk.epoch() + 1800}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrThermostatSuggestions: []tdef.ThermostatSuggestionStruct{next}}); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || !slices.Equal(changes[0].Attributes, []datatype.AttributeID{tdef.AttrThermostatSuggestions}) {
		t.Fatalf("the set told %+v, want one change of the list", changes)
	}
	clk.Advance(0)
	var got []contract.AttributeValue
	for _, c := range changes {
		for _, v := range c.Values {
			if v.ID == tdef.AttrCurrentThermostatSuggestion {
				got = append(got, v)
			}
		}
	}
	// The entry has the id of the one before it and another preset.
	want := []contract.AttributeValue{{ID: tdef.AttrCurrentThermostatSuggestion, New: next, Old: first, HasOld: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CurrentThermostatSuggestion told %+v, want %+v", got, want)
	}
}

// TestLocalTemperatureIsTold: a set of LocalTemperature is one change with the
// value before and the one after, whichever setter it comes through; an
// unchanged value is none, and neither is one the server keeps for itself with
// LTNE.
func TestLocalTemperatureIsTold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	value := func(n int16) *int16 { return &n }
	sets := func(srv *thermo.ThermostatServer) []func() error {
		return []func() error{
			func() error { return srv.SetLocalTemperature(ctx, value(2000)) },
			func() error { return srv.SetLocalTemperature(ctx, value(2000)) },
			func() error {
				return srv.SetAttributes(ctx, specbase.Values{tdef.AttrLocalTemperature: int16(2100)})
			},
			func() error { return srv.SetMeasuredTemperature(ctx, value(2200)) },
			func() error { return srv.SetMeasuredTemperature(ctx, value(2200)) },
			func() error { return srv.SetMeasuredTemperature(ctx, nil) },
			func() error { return srv.SetLocalTemperature(ctx, nil) },
		}
	}
	told := func(t *testing.T, srv *thermo.ThermostatServer) (changes []contract.Change) {
		t.Helper()
		defer srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c) })()
		for i, set := range sets(srv) {
			if err := set(); err != nil {
				t.Fatalf("set %d: %v", i, err)
			}
		}
		return changes
	}
	change := func(now, old any) contract.Change {
		return contract.Change{
			Attributes: []datatype.AttributeID{tdef.AttrLocalTemperature}, Origin: contract.OriginHostSet,
			Values: []contract.AttributeValue{{ID: tdef.AttrLocalTemperature, New: now, Old: old, HasOld: true}},
		}
	}
	want := []contract.Change{change(int16(2000), nil), change(int16(2100), int16(2000)), change(int16(2200), int16(2100)), change(nil, int16(2200))}
	if got := told(t, mustServer(thermo.NewThermostat(mschConfig()))); !reflect.DeepEqual(got, want) {
		t.Errorf("told %+v, want %+v", got, want)
	}

	hidden := thermostatConfig(0, nil)
	hidden.Features = tdef.FeatureHeating | tdef.FeatureLocalTemperatureNotExposed
	if got := told(t, mustServer(thermo.NewThermostat(hidden))); len(got) != 0 {
		t.Errorf("told %+v with LTNE, want nothing", got)
	}
}

// TestAWriteTheSinkConfirmedIsOneChange: a mode the host stores while its Sink
// runs is the host's change, and the write that finds it stored makes none.
func TestAWriteTheSinkConfirmedIsOneChange(t *testing.T) {
	t.Parallel()
	sink := &echoSink{}
	srv := newSinkHeatCool(sink)
	sink.mode = srv.SetSystemMode
	var changes []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c) })
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode, uint8(tdef.SystemModeHeat)); err != nil {
		t.Fatal(err)
	}
	want := []contract.Change{{
		Attributes: []datatype.AttributeID{tdef.AttrSystemMode}, Origin: contract.OriginHostSet,
		Values: []contract.AttributeValue{{ID: tdef.AttrSystemMode, New: uint8(tdef.SystemModeHeat), Old: uint8(tdef.SystemModeAuto), HasOld: true}},
	}}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("told %+v, want %+v", changes, want)
	}
}

// newEchoThermostat is a Thermostat with an occupancy and a running mode that
// asks sink.
func newEchoThermostat(t *testing.T, sink thermo.Sink) *thermo.ThermostatServer {
	t.Helper()
	cfg := thermostatConfig(0, nil)
	cfg.Features = tdef.FeatureHeating | tdef.FeatureCooling | tdef.FeatureAutoMode | tdef.FeatureEvents | tdef.FeatureOccupancy
	cfg.Sink = sink
	return mustNew(t, cfg)
}

// commandingListener makes srv's change listener write the server, once per
// change that is not its own write's; the write waits for the command queue.
func commandingListener(t *testing.T, srv *thermo.ThermostatServer) (told func() int) {
	t.Helper()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	calls := 0
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, tdef.AttrLocalTemperatureCalibration) {
			return
		}
		calls++
		if _, err := srv.MatterWrite(ctx, tdef.AttrLocalTemperatureCalibration, int64(calls)); err != nil {
			t.Error(err)
		}
	})
	return func() int { return calls }
}

// TestAnEchoIsToldAfterTheCommand: what a Sink reports through a host setter with
// the context it was given, from inside the command, is told once the command let go
// of its place in the queue, so a listener commands the server from where it hears it.
func TestAnEchoIsToldAfterTheCommand(t *testing.T) {
	t.Parallel()
	peer := contract.WithSubject(context.Background(), contract.InternalSubject())
	for name, echo := range map[string]func(ctx context.Context, srv *thermo.ThermostatServer) error{
		"SetSystemMode": func(ctx context.Context, srv *thermo.ThermostatServer) error {
			return srv.SetSystemMode(ctx, tdef.SystemModeHeat)
		},
		"SetOccupied": func(ctx context.Context, srv *thermo.ThermostatServer) error { return srv.SetOccupied(ctx, false) },
		"SetThermostatRunningMode": func(ctx context.Context, srv *thermo.ThermostatServer) error {
			return srv.SetThermostatRunningMode(ctx, tdef.ThermostatRunningModeCool)
		},
		"SetOccupiedHeatingSetpoint": func(ctx context.Context, srv *thermo.ThermostatServer) error {
			return srv.SetOccupiedHeatingSetpoint(ctx, 1950)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sink := &echoSink{}
			srv := newEchoThermostat(t, sink)
			told := commandingListener(t, srv)
			atEcho := -1
			sink.mode = func(ctx context.Context, _ tdef.SystemModeEnum) error {
				err := echo(ctx, srv)
				atEcho = told()
				return err
			}
			within(t, "the SystemMode write", func() {
				if _, err := srv.MatterWrite(peer, tdef.AttrSystemMode, uint8(tdef.SystemModeHeat)); err != nil {
					t.Errorf("write: %v", err)
				}
			})
			if atEcho != 0 || told() == 0 {
				t.Errorf("%d changes told inside the Sink and %d after the write, want none and at least one", atEcho, told())
			}
		})
	}
}

// TestAWriteKeepsTheRunningModeItsSinkReported: ThermostatRunningMode follows a
// change of SystemMode; the write whose mode the Sink has reported already
// changes none, so it leaves the running mode the Sink reported behind it.
func TestAWriteKeepsTheRunningModeItsSinkReported(t *testing.T) {
	t.Parallel()
	sink := &echoSink{}
	srv := newEchoThermostat(t, sink)
	sink.mode = func(ctx context.Context, m tdef.SystemModeEnum) error {
		if err := srv.SetSystemMode(ctx, m); err != nil {
			return err
		}
		return srv.SetThermostatRunningMode(ctx, tdef.ThermostatRunningModeOff)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeHeat)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(ctx, tdef.AttrThermostatRunningMode); v != uint8(tdef.ThermostatRunningModeOff) {
		t.Errorf("ThermostatRunningMode = %v, want Off, which the device reported", v)
	}
}

// echoSetter is a TemperatureSetter that reports the setpoint it takes on.
type echoSetter struct {
	srv *thermo.TemperatureControlServer
}

func (e *echoSetter) SetTemperature(ctx context.Context, target *int16, _ *uint8) error {
	return e.srv.SetTemperatureSetpoint(ctx, *target)
}

// TestATemperatureEchoIsToldAfterTheCommand is
// TestAnEchoIsToldAfterTheCommand for TemperatureControl.
func TestATemperatureEchoIsToldAfterTheCommand(t *testing.T) {
	t.Parallel()
	set := &echoSetter{}
	cfg := numberConfig(&setter{})
	cfg.Setter = set
	srv := newTC(t, cfg)
	set.srv = srv
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	command := func(target int16) error {
		_, err := srv.MatterInvoke(ctx, tc.CmdSetTemperature, tc.SetTemperatureRequest{TargetTemperature: &target})
		return err
	}
	var told []any
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		told = append(told, c.Values[0].New)
		if len(told) == 1 {
			if err := command(-1600); err != nil {
				t.Error(err)
			}
		}
	})
	within(t, "SetTemperature", func() {
		if err := command(-1700); err != nil {
			t.Error(err)
		}
	})
	if want := []any{int16(-1700), int16(-1600)}; !reflect.DeepEqual(told, want) {
		t.Errorf("told %v, want %v", told, want)
	}
}
