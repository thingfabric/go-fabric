// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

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

// TestLocalTemperatureIsToldWithoutOld: SetLocalTemperature tells no listener,
// so a set of it states the new value alone.
func TestLocalTemperatureIsToldWithoutOld(t *testing.T) {
	t.Parallel()
	srv := mustServer(thermo.NewThermostat(mschConfig()))
	var changes []contract.Change
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c) })
	unheard := int16(2000)
	if err := srv.SetLocalTemperature(context.Background(), &unheard); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrLocalTemperature: int16(2100)}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrLocalTemperature: nil}); err != nil {
		t.Fatal(err)
	}
	want := []contract.Change{
		{Attributes: []datatype.AttributeID{tdef.AttrLocalTemperature}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{{ID: tdef.AttrLocalTemperature, New: int16(2100)}}},
		{Attributes: []datatype.AttributeID{tdef.AttrLocalTemperature}, Origin: contract.OriginHostSet, Values: []contract.AttributeValue{{ID: tdef.AttrLocalTemperature}}},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("told %+v, want %+v", changes, want)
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
