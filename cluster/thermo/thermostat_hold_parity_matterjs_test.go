// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

// TemperatureSetpointHold, TemperatureSetpointHoldDuration and
// ThermostatRunningState, the optional attributes a week-program
// thermostat serves (issue #273). matter.js at 2fc8945be serves them as plain
// state: #setupThermostatLogic initialises temperatureSetpointHoldDuration to
// null when temperatureSetpointHold is present
// (packages/node/src/behaviors/thermostat/ThermostatServer.ts:851-855), leaves
// setpointHoldExpiryTimestamp unset (:858-866) and runs no hold timer (:867,
// #handleTemperatureSetpointHoldChange commented out); with
// ThermostatSuggestions a hold change re-evaluates the suggestions
// (#reevaluateSuggestions, ThermostatServer.ts:2275). connectedhomeip hands a write of
// the hold or its duration to a hold delegate
// (src/app/clusters/thermostat-server/ThermostatClusterHold.cpp:71-114 at
// 043d5633) and takes ThermostatRunningState from its delegate
// (GetRunningState, ThermostatClusterBase.cpp:254-262). The hold write
// reaching the host through the Sink follows that delegate.
package thermo_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// newHoldThermostat is a HEAT+COOL+AUTO thermostat serving the hold (off)
// and the running state (idle), on sink.
func newHoldThermostat(t *testing.T, sink thermo.Sink) *thermo.ThermostatServer {
	t.Helper()
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	cfg.Sink = sink
	hold, running := tdef.TemperatureSetpointHoldSetpointHoldOff, tdef.RelayStateBitmap(0)
	cfg.TemperatureSetpointHold, cfg.ThermostatRunningState = &hold, &running
	srv, err := thermo.NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// holdChangeRecorder collects what the change notifier reports.
type holdChangeRecorder struct {
	mu      sync.Mutex
	changes []contract.Change
}

func recordHoldChanges(t *testing.T, srv *thermo.ThermostatServer) *holdChangeRecorder {
	t.Helper()
	r := &holdChangeRecorder{}
	t.Cleanup(srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		r.mu.Lock()
		r.changes = append(r.changes, c)
		r.mu.Unlock()
	}))
	return r
}

func (r *holdChangeRecorder) attrs(origin contract.Origin) []datatype.AttributeID {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []datatype.AttributeID
	for _, c := range r.changes {
		if c.Origin == origin {
			out = append(out, c.Attributes...)
		}
	}
	return out
}

// TestTemperatureSetpointHoldServedOnRequest: without the configuration
// none of the optional attributes is served; with the hold the server
// serves it and its duration, null. matter.js sets
// temperatureSetpointHoldDuration to null when the hold is present
// (ThermostatServer.ts:851-855), and ValidatedElements.ts:252 counts a
// defined state as implemented. SetpointHoldExpiryTimestamp is not
// served (left unset, ThermostatServer.ts:858-866); with the running
// state ThermostatRunningState.
func TestTemperatureSetpointHoldServedOnRequest(t *testing.T) {
	t.Parallel()
	optional := []datatype.AttributeID{
		tdef.AttrTemperatureSetpointHold, tdef.AttrTemperatureSetpointHoldDuration,
		tdef.AttrThermostatRunningState, tdef.AttrSetpointHoldExpiryTimestamp,
	}

	plain := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
	for _, id := range optional {
		if slices.Contains(plain.MatterDescribe().Attributes, id) {
			t.Errorf("attribute 0x%04X served without the configuration", id)
		}
		if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); ok {
			t.Errorf("attribute 0x%04X readable without the configuration", id)
		}
	}
	_, err := plain.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold, uint8(1))
	if got := sinkStatus(t, err); got != contract.StatusUnsupportedAttribute {
		t.Errorf("hold write without the hold: %s, want UNSUPPORTED_ATTRIBUTE", got)
	}

	srv := newHoldThermostat(t, nil)
	attrs := srv.MatterDescribe().Attributes
	for _, id := range optional[:3] {
		if !slices.Contains(attrs, id) {
			t.Errorf("attribute 0x%04X not in AttributeList %v", id, attrs)
		}
	}
	if slices.Contains(attrs, tdef.AttrSetpointHoldExpiryTimestamp) {
		t.Error("SetpointHoldExpiryTimestamp served; matter.js leaves it unset")
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); !ok || v != uint8(0) {
		t.Errorf("TemperatureSetpointHold = %v, %v; want 0 (SetpointHoldOff)", v, ok)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHoldDuration); !ok || v != nil {
		t.Errorf("TemperatureSetpointHoldDuration = %v, %v; want null", v, ok)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrThermostatRunningState); !ok || v != uint16(0) {
		t.Errorf("ThermostatRunningState = %v, %v; want 0", v, ok)
	}
}

// TestNewRefusesAnInitialHoldOutsideItsType: a hold outside
// TemperatureSetpointHoldEnum and a running state with a bit
// RelayStateBitmap does not define are refused at construction.
func TestNewRefusesAnInitialHoldOutsideItsType(t *testing.T) {
	t.Parallel()
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	bad := tdef.TemperatureSetpointHoldEnum(2)
	cfg.TemperatureSetpointHold = &bad
	if _, err := thermo.NewThermostat(cfg); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("hold 2: %v, want specserver.ErrInvalidValue", err)
	}
	cfg = thermo.DefaultThermostatConfig(versiontest.Profile())
	reserved := tdef.RelayStateBitmap(1 << 7)
	cfg.ThermostatRunningState = &reserved
	if _, err := thermo.NewThermostat(cfg); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("running state 0x0080: %v, want specserver.ErrInvalidValue", err)
	}
}

// TestTemperatureSetpointHoldWriteGoesThroughTheSink: a controller's hold
// write reaches the Sink before it is stored and is reported as the
// controller's write; the same value again is no change and does not call
// the Sink (#noteIfChanged, Datasource.ts:1692-1697 at 2fc8945be). matter.js
// tells no device of the hold: its #handleTemperatureSetpointHoldChange is
// not wired (ThermostatServer.ts:867) — the Sink call is this module's.
func TestTemperatureSetpointHoldWriteGoesThroughTheSink(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newHoldThermostat(t, sink)
	rec := recordHoldChanges(t, srv)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	on := uint8(tdef.TemperatureSetpointHoldSetpointHoldOn)
	if _, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHold, on); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHold, on); err != nil {
		t.Fatal(err)
	}
	if got, want := sink.recorded(), []sinkCall{{hold: true, holdValue: on}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Sink calls = %+v, want %+v", got, want)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); v != on {
		t.Errorf("TemperatureSetpointHold = %v, want SetpointHoldOn", v)
	}
	if got, want := rec.attrs(contract.OriginControllerWrite), []datatype.AttributeID{tdef.AttrTemperatureSetpointHold}; !reflect.DeepEqual(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
}

// TestTemperatureSetpointHoldRefusal: the host's refusal refuses the write
// as a SystemMode refusal does — a status error passes through, any other
// answers FAILURE — and nothing is stored or reported.
func TestTemperatureSetpointHoldRefusal(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want contract.Status
	}{
		{"status passes through", spec.Errorf(contract.StatusBusy, "device busy"), contract.StatusBusy},
		{"plain error is FAILURE", errors.New("radio timeout"), contract.StatusFailure},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sink := &recordingThermoSink{err: c.err}
			srv := newHoldThermostat(t, sink)
			rec := recordHoldChanges(t, srv)
			_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold, uint8(1))
			if got := sinkStatus(t, err); got != c.want {
				t.Errorf("status = %s, want %s", got, c.want)
			}
			if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); v != uint8(0) {
				t.Errorf("TemperatureSetpointHold = %v after a refusal, want 0", v)
			}
			if got := rec.attrs(contract.OriginControllerWrite); len(got) != 0 {
				t.Errorf("a refused write reported %v", got)
			}
		})
	}
}

// TestTemperatureSetpointHoldWriteChecks: a value outside
// TemperatureSetpointHoldEnum is CONSTRAINT_ERROR before the Sink;
// ThermostatRunningState ("R V") is read-only; without a Sink the hold is
// stored as matter.js stores it.
func TestTemperatureSetpointHoldWriteChecks(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newHoldThermostat(t, sink)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if got := sinkStatus(t, func() error { _, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHold, uint8(2)); return err }()); got != contract.StatusConstraintError {
		t.Errorf("hold 2: %s, want CONSTRAINT_ERROR", got)
	}
	if got := sinkStatus(t, func() error { _, err := srv.MatterWrite(ctx, tdef.AttrThermostatRunningState, uint16(1)); return err }()); got != contract.StatusUnsupportedWrite {
		t.Errorf("running state write: %s, want UNSUPPORTED_WRITE", got)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times for refused writes, want 0", n)
	}

	alone := newHoldThermostat(t, nil)
	if _, err := alone.MatterWrite(ctx, tdef.AttrTemperatureSetpointHold, uint8(1)); err != nil {
		t.Fatal(err)
	}
	if v, _ := alone.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); v != uint8(1) {
		t.Errorf("TemperatureSetpointHold = %v without a Sink, want 1 stored", v)
	}
}

// TestTemperatureSetpointHoldDurationIsPlainState: the duration is stored
// as written, null included, within "max 1440", without the Sink and
// without a hold timer (matter.js's #handleTemperatureSetpointHoldChange is
// commented out, ThermostatServer.ts:872-888).
func TestTemperatureSetpointHoldDurationIsPlainState(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newHoldThermostat(t, sink)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHoldDuration, uint16(90)); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHoldDuration); v != uint16(90) {
		t.Errorf("TemperatureSetpointHoldDuration = %v, want 90", v)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHoldDuration, nil); err != nil {
		t.Fatal(err)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHoldDuration); !ok || v != nil {
		t.Errorf("TemperatureSetpointHoldDuration = %v, %v; want null", v, ok)
	}
	if got := sinkStatus(t, func() error {
		_, err := srv.MatterWrite(ctx, tdef.AttrTemperatureSetpointHoldDuration, uint16(1441))
		return err
	}()); got != contract.StatusConstraintError {
		t.Errorf("duration 1441: %s, want CONSTRAINT_ERROR", got)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times for the duration, want 0", n)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); v != uint8(0) {
		t.Errorf("TemperatureSetpointHold = %v after duration writes, want 0 (no hold timer)", v)
	}
}

// TestInboundHoldAndRunningState: the device's own hold and relay state
// are stored and reported as the host's change, without the Sink; a value
// outside its type, or an attribute the server does not serve, changes
// nothing. The error the setters return for it is not checked here.
func TestInboundHoldAndRunningState(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: errors.New("must not be called")}
	srv := newHoldThermostat(t, sink)
	rec := recordHoldChanges(t, srv)

	srv.SetTemperatureSetpointHold(context.Background(), tdef.TemperatureSetpointHoldSetpointHoldOn)
	srv.SetTemperatureSetpointHold(context.Background(), tdef.TemperatureSetpointHoldSetpointHoldOn) // unchanged: not reported
	srv.SetTemperatureSetpointHold(context.Background(), 2)                                          // outside the enum: ignored
	heating := tdef.RelayStateHeat | tdef.RelayStateHeatStage2
	srv.SetThermostatRunningState(context.Background(), heating)
	srv.SetThermostatRunningState(context.Background(), 1<<7) // reserved bit: ignored

	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); v != uint8(1) {
		t.Errorf("TemperatureSetpointHold = %v, want SetpointHoldOn", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrThermostatRunningState); v != uint16(heating) {
		t.Errorf("ThermostatRunningState = %v, want 0x%04X", v, heating)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times by the inbound setters, want 0", n)
	}
	want := []datatype.AttributeID{tdef.AttrTemperatureSetpointHold, tdef.AttrThermostatRunningState}
	if got := rec.attrs(contract.OriginHostSet); !reflect.DeepEqual(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}

	plain := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
	plain.SetTemperatureSetpointHold(context.Background(), 1)
	plain.SetThermostatRunningState(context.Background(), 1)
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrTemperatureSetpointHold); ok {
		t.Error("the inbound hold served an attribute the configuration left out")
	}
}

// TestTypedSetOfHoldAndRunningState: the typed server's Set stores the
// hold, its duration and the running state as the host's change, without
// the Sink, and Get reads them back.
func TestTypedSetOfHoldAndRunningState(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: errors.New("must not be called")}
	typed := wrapseam.Wrap[tdef.Server](newHoldThermostat(t, sink))
	on := tdef.TemperatureSetpointHoldSetpointHoldOn
	minutes := uint16(45)
	cooling := tdef.RelayStateCool | tdef.RelayStateFan
	if err := typed.Set(context.Background(), tdef.Patch{
		TemperatureSetpointHold: &on, TemperatureSetpointHoldDuration: new(spec.ValueOf(minutes)), ThermostatRunningState: &cooling,
	}); err != nil {
		t.Fatal(err)
	}
	st := typed.Get(context.Background())
	if st.TemperatureSetpointHold != on || st.ThermostatRunningState != cooling {
		t.Errorf("state hold %v running %v, want %v / %v", st.TemperatureSetpointHold, st.ThermostatRunningState, on, cooling)
	}
	if st.TemperatureSetpointHoldDuration == nil || *st.TemperatureSetpointHoldDuration != 45 {
		t.Errorf("TemperatureSetpointHoldDuration = %v, want 45", st.TemperatureSetpointHoldDuration)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times by Set, want 0", n)
	}
}
