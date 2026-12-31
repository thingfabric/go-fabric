// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sinkCall is one call a recordingSink saw.
type sinkCall struct {
	systemMode bool
	mode       uint8
	attrID     datatype.AttributeID
	value      int16
	companions []tdef.SetpointChange
	// hold is a SetTemperatureSetpointHold call with holdValue.
	hold      bool
	holdValue uint8
}

// recordingThermoSink records every call and refuses each with err.
type recordingThermoSink struct {
	mu    sync.Mutex
	calls []sinkCall
	err   error
}

func (r *recordingThermoSink) SetSystemMode(_ context.Context, mode tdef.SystemModeEnum) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sinkCall{systemMode: true, mode: uint8(mode)})
	return r.err
}

func (r *recordingThermoSink) SetSetpoint(_ context.Context, attrID datatype.AttributeID, value int16, companions []tdef.SetpointChange) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sinkCall{attrID: attrID, value: value, companions: companions})
	return r.err
}

func (r *recordingThermoSink) SetTemperatureSetpointHold(_ context.Context, hold tdef.TemperatureSetpointHoldEnum) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, sinkCall{hold: true, holdValue: uint8(hold)})
	return r.err
}

func (r *recordingThermoSink) recorded() []sinkCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sinkCall(nil), r.calls...)
}

func newSinkHeatCool(sink thermo.Sink) *thermo.ThermostatServer {
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile()) // HEAT+COOL+AUTO, heat 2000, cool 2600, deadband 2.0 °C
	cfg.Sink = sink
	return mustServer(thermo.NewThermostat(cfg))
}

func sinkStatus(t *testing.T, err error) contract.Status {
	t.Helper()
	var sc im.StatusCodeError
	if !errors.As(err, &sc) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sc.MatterStatusCode()
}

// TestSinkRefusalKeepsTheStoredSetpoint: a refused occupied-setpoint write
// answers FAILURE and stores nothing — matter.js refuses in
// occupied*Setpoint$Changing, before the state changes
// (ThermostatServer.ts:1068-1073 at 2fc8945be).
func TestSinkRefusalKeepsTheStoredSetpoint(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: errors.New("radio timeout")}
	srv := newSinkHeatCool(sink)
	_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint, int16(2500))
	if err == nil {
		t.Fatal("refused write answered success")
	}
	if got := sinkStatus(t, err); got != contract.StatusFailure {
		t.Errorf("status = %s, want FAILURE", got)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedHeatingSetpoint, "heat"); got != 2000 {
		t.Errorf("OccupiedHeatingSetpoint = %d after a refusal, want 2000", got)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 2600 {
		t.Errorf("OccupiedCoolingSetpoint = %d after a refusal, want 2600 (the companion stays)", got)
	}
	if n := len(sink.recorded()); n != 1 {
		t.Errorf("Sink called %d times, want 1", n)
	}
}

// TestSinkStatusErrorPassesThrough: a refusal that carries an IM status
// answers with it.
func TestSinkStatusErrorPassesThrough(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: spec.Errorf(contract.StatusBusy, "device busy")}
	srv := newSinkHeatCool(sink)
	_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode, uint8(tdef.SystemModeHeat))
	if got := sinkStatus(t, err); got != contract.StatusBusy {
		t.Errorf("status = %s, want BUSY", got)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode); v != uint8(tdef.SystemModeAuto) {
		t.Errorf("SystemMode = %v after a refusal, want Auto", v)
	}
}

// TestSinkSeesSystemModeAndTheCompanions: an accepted SystemMode write is
// stored after the Sink saw it; an accepted setpoint write hands the Sink
// what the reconcile moves with it — raising the heating setpoint to
// 25.00 °C under a 2.0 °C deadband moves the cooling setpoint to 27.00 °C
// (matter.js #reconcileSetpoints → #fixSetpointRange) — and both are
// stored.
func TestSinkSeesSystemModeAndTheCompanions(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newSinkHeatCool(sink)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeCool)); err != nil {
		t.Fatalf("SystemMode: %v", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode); v != uint8(tdef.SystemModeCool) {
		t.Errorf("SystemMode = %v, want Cool", v)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int16(2500)); err != nil {
		t.Fatalf("OccupiedHeatingSetpoint: %v", err)
	}
	want := []sinkCall{
		{systemMode: true, mode: uint8(tdef.SystemModeCool)},
		{
			attrID: tdef.AttrOccupiedHeatingSetpoint, value: 2500,
			companions: []tdef.SetpointChange{{AttrID: tdef.AttrOccupiedCoolingSetpoint, Value: 2700}},
		},
	}
	if got := sink.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sink calls = %+v, want %+v", got, want)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 2700 {
		t.Errorf("OccupiedCoolingSetpoint = %d, want 2700", got)
	}
}

// TestSinkNotCalledForLimitsOrRefusedWrites: limits are configuration and
// do not reach the Sink; a write the server's own rules refuse
// (#assertSetpointWithinLimits) does not either.
func TestSinkNotCalledForLimitsOrRefusedWrites(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newSinkHeatCool(sink)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrMaxHeatSetpointLimit, int16(2800)); err != nil {
		t.Fatalf("MaxHeatSetpointLimit: %v", err)
	}
	_, err := srv.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int16(2900))
	if got := sinkStatus(t, err); got != contract.StatusConstraintError {
		t.Errorf("setpoint above its limit: status %s, want CONSTRAINT_ERROR", got)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times, want 0", n)
	}
}

// TestSetpointRaiseLowerGoesThroughTheSink: Both on a HEAT+COOL thermostat
// is one Sink call — the cooling setpoint as the primary, the heating
// setpoint its companion (matter.js ThermostatServer.ts:437-438 at
// 2fc8945be assigns cooling first); a single-mode command is one call with
// no companions; a refusal stores neither.
func TestSetpointRaiseLowerGoesThroughTheSink(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newSinkHeatCool(sink)
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeBoth, 3)
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeHeat, -2)
	want := []sinkCall{
		{
			attrID: tdef.AttrOccupiedCoolingSetpoint, value: 2630,
			companions: []tdef.SetpointChange{{AttrID: tdef.AttrOccupiedHeatingSetpoint, Value: 2030}},
		},
		{attrID: tdef.AttrOccupiedHeatingSetpoint, value: 2010},
	}
	if got := sink.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sink calls = %+v, want %+v", got, want)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 2630 {
		t.Errorf("OccupiedCoolingSetpoint = %d, want 2630", got)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedHeatingSetpoint, "heat"); got != 2010 {
		t.Errorf("OccupiedHeatingSetpoint = %d, want 2010", got)
	}

	refusing := &recordingThermoSink{err: errors.New("no")}
	srv = newSinkHeatCool(refusing)
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.CmdSetpointRaiseLower,
		tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeBoth, Amount: 3})
	if got := sinkStatus(t, err); got != contract.StatusFailure {
		t.Errorf("refused SetpointRaiseLower: status %s, want FAILURE", got)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 2600 {
		t.Errorf("OccupiedCoolingSetpoint = %d after a refusal, want 2600", got)
	}
	if got := readSetpoint(t, srv, tdef.AttrOccupiedHeatingSetpoint, "heat"); got != 2000 {
		t.Errorf("OccupiedHeatingSetpoint = %d after a refusal, want 2000", got)
	}
	if n := len(refusing.recorded()); n != 1 {
		t.Errorf("Sink called %d times, want 1", n)
	}
}

// TestUnchangedValueDoesNotCallTheSink: a write of the stored SystemMode
// or setpoint, and a SetpointRaiseLower that moves nothing, answer SUCCESS
// without the Sink — matter.js Datasource.ts:1692-1697 notes no change for
// an equal value on commit and :1399-1409 with :1614-1617 fires $Changing
// only for changed fields (2fc8945be).
// A cooling-only Both moves one setpoint, which travels alone.
func TestUnchangedValueDoesNotCallTheSink(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: errors.New("must not be called")}
	srv := newSinkHeatCool(sink)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int16(2000)); err != nil {
		t.Errorf("unchanged OccupiedHeatingSetpoint: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrSystemMode, uint8(tdef.SystemModeAuto)); err != nil {
		t.Errorf("unchanged SystemMode: %v", err)
	}
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeBoth, 0)
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times for unchanged values, want 0", n)
	}

	coolSink := &recordingThermoSink{}
	cfg := thermo.ThermostatConfig{
		Version:                 versiontest.Profile(),
		Features:                tdef.FeatureCooling,
		AbsMinCoolSetpointLimit: 1600,
		AbsMaxCoolSetpointLimit: 3200,
		InitialCoolingSetpoint:  2600,
		Sink:                    coolSink,
	}
	cool := mustServer(thermo.NewThermostat(cfg))
	invokeSetpointRaiseLower(t, cool, tdef.SetpointRaiseLowerModeBoth, 1)
	want := []sinkCall{{attrID: tdef.AttrOccupiedCoolingSetpoint, value: 2610}}
	if got := coolSink.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sink calls = %+v, want %+v", got, want)
	}
}

// TestInboundSettersDoNotCallTheSink: the device's own SystemMode and
// setpoints are stored without the Sink and reported through the change
// notifier; a setpoint runs the write's reconcile (the companion moves
// and is reported) and is clamped to its limits rather than refused.
func TestInboundSettersDoNotCallTheSink(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{err: errors.New("must not be called")}
	srv := newSinkHeatCool(sink)
	var mu sync.Mutex
	var reported []datatype.AttributeID
	unsub := srv.OnAttributeChange(func(_ context.Context, change contract.Change) {
		ids := change.Attributes
		mu.Lock()
		reported = append(reported, ids...)
		mu.Unlock()
	})
	defer unsub()

	srv.SetSystemMode(context.Background(), tdef.SystemModeHeat)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode); v != uint8(tdef.SystemModeHeat) {
		t.Errorf("SystemMode = %v, want Heat", v)
	}
	srv.SetOccupiedHeatingSetpoint(context.Background(), 2500)
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 2700 {
		t.Errorf("OccupiedCoolingSetpoint = %d, want 2700 (reconciled)", got)
	}
	srv.SetOccupiedCoolingSetpoint(context.Background(), 9000) // above MaxCoolSetpointLimit 3200: clamped
	if got := readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); got != 3200 {
		t.Errorf("OccupiedCoolingSetpoint = %d, want 3200 (clamped)", got)
	}
	if n := len(sink.recorded()); n != 0 {
		t.Errorf("Sink called %d times by the inbound setters, want 0", n)
	}
	mu.Lock()
	got := append([]datatype.AttributeID(nil), reported...)
	mu.Unlock()
	want := []datatype.AttributeID{
		tdef.AttrSystemMode,
		tdef.AttrOccupiedCoolingSetpoint, tdef.AttrOccupiedHeatingSetpoint, // one change, ascending
		tdef.AttrOccupiedCoolingSetpoint,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
}

// TestInboundSystemModeTheSelectionCannotServe is refused and changes
// nothing: Cool on a heating-only thermostat (SystemModeEnum Cool is
// "[COOL]").
func TestInboundSystemModeTheSelectionCannotServe(t *testing.T) {
	t.Parallel()
	srv := newHeatOnly()
	srv.SetSystemMode(context.Background(), tdef.SystemModeCool)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrSystemMode); v != uint8(tdef.SystemModeHeat) {
		t.Errorf("SystemMode = %v, want Heat kept", v)
	}
	srv.SetOccupiedCoolingSetpoint(context.Background(), 2000) // no COOL: ignored
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedCoolingSetpoint); ok {
		t.Error("OccupiedCoolingSetpoint served without COOL")
	}
}

// TestSetpointRaiseLowerKeepsTheDeadband: Heat or Cool on an AUTO
// thermostat moves the other setpoint along when the deadband would be
// violated — one Sink call, cooling primary, heating companion — and
// leaves it alone otherwise. The setpoints move as in the
// branches of matter.js for SetpointRaiseLowerMode.Cool and .Heat
// (ThermostatServer.ts:447-489 at 2fc8945be); the Sink call is this module's.
func TestSetpointRaiseLowerKeepsTheDeadband(t *testing.T) {
	t.Parallel()
	sink := &recordingThermoSink{}
	srv := newSinkHeatCool(sink)                                           // heat 2000, cool 2600, deadband 200
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeHeat, 50)  // heat 2500: cool must reach 2700
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeCool, -60) // cool 2100: heat must reach 1900
	invokeSetpointRaiseLower(t, srv, tdef.SetpointRaiseLowerModeCool, 10)  // cool 2200: deadband kept, heat stays
	want := []sinkCall{
		{
			attrID: tdef.AttrOccupiedCoolingSetpoint, value: 2700,
			companions: []tdef.SetpointChange{{AttrID: tdef.AttrOccupiedHeatingSetpoint, Value: 2500}},
		},
		{
			attrID: tdef.AttrOccupiedCoolingSetpoint, value: 2100,
			companions: []tdef.SetpointChange{{AttrID: tdef.AttrOccupiedHeatingSetpoint, Value: 1900}},
		},
		{attrID: tdef.AttrOccupiedCoolingSetpoint, value: 2200},
	}
	if got := sink.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("Sink calls = %+v, want %+v", got, want)
	}
	if h, c := readSetpoint(t, srv, tdef.AttrOccupiedHeatingSetpoint, "heat"), readSetpoint(t, srv, tdef.AttrOccupiedCoolingSetpoint, "cool"); h != 1900 || c != 2200 {
		t.Errorf("setpoints heat %d cool %d, want 1900 / 2200", h, c)
	}
}
