// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

// The rules of the TEVT events (events.go) beyond matter.js's
// ThermostatEventsTest.ts (events_parity_matterjs_test.go): the gate, the
// EventList per selection, no event for an unchanged value, the payloads
// of each event, the setpoint events of every path that moves a setpoint,
// the events of the start, and the endpoint.

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"

	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

func TestEventsNeedTEVT(t *testing.T) {
	t.Parallel()
	srv, rec := tevtServer(t, tdef.FeatureHeating|tdef.FeatureCooling|tdef.FeatureAutoMode)
	if got := srv.MatterDescribe().Events; len(got) != 0 {
		t.Fatalf("EventList %v without TEVT", got)
	}
	v := int16(2100)
	srv.SetLocalTemperature(context.Background(), &v)
	srv.SetSystemMode(context.Background(), tdef.SystemModeCool)
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint, int16(2100)); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetThermostatRunningMode(context.Background(), tdef.ThermostatRunningModeHeat); !isStatus(err, contract.StatusUnsupportedAttribute) {
		t.Errorf("SetThermostatRunningMode without TEVT: %v, want UnsupportedAttribute", err)
	}
	wantIDs(t, rec.take())
}

func TestEventListFollowsTheSelection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		features tdef.Feature
		want     []datatype.EventID
	}{
		"heat": {featHeatTEVT, []datatype.EventID{tdef.EventSystemModeChange, tdef.EventLocalTemperatureChange, tdef.EventSetpointChange, tdef.EventRunningStateChange}},
		"ltne": {featHeatTEVT | tdef.FeatureLocalTemperatureNotExposed, []datatype.EventID{tdef.EventSystemModeChange, tdef.EventSetpointChange, tdef.EventRunningStateChange}},
		"auto+occ": {featAutoTEVT | tdef.FeatureOccupancy, []datatype.EventID{
			tdef.EventSystemModeChange, tdef.EventLocalTemperatureChange, tdef.EventOccupancyChange,
			tdef.EventSetpointChange, tdef.EventRunningStateChange, tdef.EventRunningModeChange,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _ := tevtServer(t, tc.features)
			got := srv.MatterDescribe().Events
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("EventList %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEventsOnlyForAChange(t *testing.T) {
	t.Parallel()
	srv, rec := tevtServer(t, featAutoTEVT)
	srv.SetSystemMode(context.Background(), tdef.SystemModeAuto) // the default
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint, int16(2000)); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetThermostatRunningMode(context.Background(), tdef.ThermostatRunningModeOff); err != nil {
		t.Fatal(err)
	}
	srv.SetLocalTemperature(context.Background(), nil) // null, as it starts
	wantIDs(t, rec.take())
	v := int16(1900)
	srv.SetLocalTemperature(context.Background(), &v)
	// The null waits for the end of the 60 s window (the ported cases).
	srv.SetLocalTemperature(context.Background(), nil)
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventLocalTemperatureChange))
	if e := got[0].data.(tdef.LocalTemperatureChangeEvent); e.CurrentLocalTemperature.Null || e.CurrentLocalTemperature.Value != 1900 {
		t.Errorf("event %+v, want 1900", e)
	}
}

// A change of an unoccupied setpoint is reported with an Occupancy of 0, one
// of a user limit not at all; a setpoint the deadband moves has its own event.
func TestSetpointChangeEvents(t *testing.T) {
	t.Parallel()
	occ := false
	srv, rec := tevtServer(t, featAutoTEVT|tdef.FeatureOccupancy, func(c *thermo.ThermostatConfig) { c.Occupied = &occ })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterWrite(ctx, tdef.AttrUnoccupiedHeatingSetpoint, int16(1800)); err != nil {
		t.Fatal(err)
	}
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventSetpointChange))
	if e := got[0].data.(tdef.SetpointChangeEvent); e.SystemMode != tdef.SystemModeHeat || e.Occupancy == nil || *e.Occupancy != 0 || *e.PreviousSetpoint != 2000 || e.CurrentSetpoint != 1800 {
		t.Errorf("event %+v", e)
	}
	if _, err := srv.MatterWrite(ctx, tdef.AttrMinHeatSetpointLimit, int16(800)); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, rec.take())
	// The deadband (2.0 °C) pushes the occupied cooling setpoint up with
	// the heating one.
	if _, err := srv.MatterWrite(ctx, tdef.AttrOccupiedHeatingSetpoint, int16(2500)); err != nil {
		t.Fatal(err)
	}
	got = rec.take()
	wantIDs(t, got, uint32(tdef.EventSetpointChange), uint32(tdef.EventSetpointChange))
	if e := got[1].data.(tdef.SetpointChangeEvent); e.SystemMode != tdef.SystemModeCool || *e.Occupancy != tdef.OccupancyOccupied || *e.PreviousSetpoint != 2600 || e.CurrentSetpoint != 2700 {
		t.Errorf("companion event %+v", e)
	}
}

// The command paths and the host's SetAttributes emit too, on their
// endpoints.
func TestEventsOfCommandsAndHostSets(t *testing.T) {
	t.Parallel()
	srv, rec := tevtServer(t, featAutoTEVT)
	ctx := im.WithCommandPath(context.Background(), im.ConcreteCommandPath{Endpoint: 7, Cluster: tdef.ClusterID, Command: tdef.CmdSetpointRaiseLower})
	if _, err := srv.MatterInvoke(ctx, tdef.CmdSetpointRaiseLower, tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 10}); err != nil {
		t.Fatal(err)
	}
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventSetpointChange))
	if got[0].endpoint != 7 || got[0].data.(tdef.SetpointChangeEvent).CurrentSetpoint != 2100 {
		t.Errorf("command event %+v", got[0])
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrSystemMode: uint8(tdef.SystemModeHeat), tdef.AttrLocalTemperature: int16(2050)}); err != nil {
		t.Fatal(err)
	}
	got = rec.take()
	// SystemMode Heat sets ThermostatRunningMode Heat (the rule
	// followSystemModeLocked cites), so RunningModeChange follows.
	wantIDs(t, got, uint32(tdef.EventSystemModeChange), uint32(tdef.EventLocalTemperatureChange), uint32(tdef.EventRunningModeChange))
	if got[0].endpoint != 3 {
		t.Errorf("host event on endpoint %d, want the stamped 3", got[0].endpoint)
	}
	srv.SetOccupiedCoolingSetpoint(context.Background(), 2900)
	got = rec.take()
	wantIDs(t, got, uint32(tdef.EventSetpointChange))
}

// A direct write of the setpoint in effect clears the active preset, and
// the cleared handle emits ActivePresetChange (events.go).
func TestDirectSetpointWriteClearsThePresetWithAnEvent(t *testing.T) {
	t.Parallel()
	cfg := thermostatConfig(5, []tdef.PresetStruct{newPreset(withHandle([]byte{0x01}))})
	cfg.Features |= tdef.FeatureEvents
	srv := mustNew(t, cfg)
	rec := &payloadRecorder{}
	srv.SetMatterEventEmitter(rec)
	ctx := im.WithCommandPath(context.Background(), im.ConcreteCommandPath{Endpoint: 1, Cluster: tdef.ClusterID, Command: tdef.CmdSetActivePresetRequest})
	if _, err := srv.MatterInvoke(ctx, tdef.CmdSetActivePresetRequest, tdef.SetActivePresetRequestRequest{PresetHandle: spec.ValueOf([]byte{0x01})}); err != nil {
		t.Fatal(err)
	}
	_ = rec.take()
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.AttrOccupiedHeatingSetpoint, int16(2100)); err != nil {
		t.Fatal(err)
	}
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventSetpointChange), uint32(tdef.EventActivePresetChange))
	if e := got[1].data.(tdef.ActivePresetChangeEvent); !e.CurrentPresetHandle.Null || e.PreviousPresetHandle.Null {
		t.Errorf("event %+v", e)
	}
}

// The events of the start — a stale handle cleared, a setpoint the initial
// reconcile moved, the active preset that move ends — wait for the
// endpoint and go out once, at the first SetEndpoint.
func TestStartupEventsWaitForTheEndpoint(t *testing.T) {
	t.Parallel()
	stale := filled(16, 9)
	cfg := fullConfig(func(cfg *thermo.ThermostatConfig) {
		cfg.ActiveScheduleHandle = stale
		cfg.InitialCoolingSetpoint = 2025 // the deadband 25 moves it to 2250
	})
	srv := mustNew(t, cfg)
	rec := &payloadRecorder{}
	srv.SetMatterEventEmitter(rec)
	wantIDs(t, rec.take())
	srv.SetEndpoint(5)
	got := rec.take()
	wantIDs(t, got, uint32(tdef.EventActiveScheduleChange), uint32(tdef.EventSetpointChange))
	for _, e := range got {
		if e.endpoint != 5 {
			t.Errorf("start-up event %+v not on the stamped endpoint 5", e)
		}
	}
	if e := got[1].data.(tdef.SetpointChangeEvent); e.SystemMode != tdef.SystemModeCool || *e.PreviousSetpoint != 2025 || e.CurrentSetpoint != 2250 {
		t.Errorf("SetpointChange %+v, want Cool 2025 to 2250", e)
	}
	if e := got[0].data.(tdef.ActiveScheduleChangeEvent); !bytes.Equal(e.PreviousScheduleHandle.Value, stale) || !e.CurrentScheduleHandle.Null {
		t.Errorf("ActiveScheduleChange %+v, want the stale handle to null", e)
	}
	srv.SetEndpoint(5) // a reassembly: nothing again
	wantIDs(t, rec.take())

	presetHandle := []byte{0x01}
	pcfg := thermostatConfig(5, []tdef.PresetStruct{newPreset(withHandle(presetHandle))})
	pcfg.Features |= tdef.FeatureEvents
	pcfg.ActivePresetHandle = presetHandle
	pcfg.InitialHeatingSetpoint = 3100
	psrv := mustNew(t, pcfg)
	prec := &payloadRecorder{}
	psrv.SetMatterEventEmitter(prec)
	psrv.SetEndpoint(2)
	recorded := prec.of(uint32(tdef.EventActivePresetChange))
	presets := make([]tdef.ActivePresetChangeEvent, 0, len(recorded))
	for _, d := range recorded {
		presets = append(presets, d.(tdef.ActivePresetChangeEvent))
	}
	if len(presets) != 1 || !bytes.Equal(presets[0].PreviousPresetHandle.Value, presetHandle) || !presets[0].CurrentPresetHandle.Null {
		t.Errorf("ActivePresetChange %+v, want the preset the reconcile ended to null", presets)
	}
}

// A host list that drops the active schedule clears the handle, and the
// clear emits; the command that keeps the handle emits nothing, one
// without a command path emits on the stamped endpoint.
func TestActiveScheduleChangeFromEverySource(t *testing.T) {
	t.Parallel()
	c := onlineEvents(t, fullConfig())
	if err := c.srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{newSchedule(), newSchedule()}); err != nil {
		t.Fatal(err)
	}
	list := c.srv.Schedules()
	first := list[0].ScheduleHandle.Value
	c.record()
	invoke := func(h []byte) {
		t.Helper()
		if _, err := c.srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tdef.CmdSetActiveScheduleRequest, tdef.SetActiveScheduleRequestRequest{ScheduleHandle: h}); err != nil {
			t.Fatal(err)
		}
	}
	invoke(first)
	invoke(first)
	got := c.rec.take()
	wantIDs(t, got, uint32(tdef.EventActiveScheduleChange))
	if got[0].endpoint != 1 {
		t.Errorf("event on endpoint %d, want the stamped 1", got[0].endpoint)
	}
	if err := c.srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{list[1]}); err != nil {
		t.Fatal(err)
	}
	got = c.rec.take()
	wantIDs(t, got, uint32(tdef.EventActiveScheduleChange))
	if e := got[0].data.(tdef.ActiveScheduleChangeEvent); !bytes.Equal(e.PreviousScheduleHandle.Value, first) || !e.CurrentScheduleHandle.Null {
		t.Errorf("event %+v, want the dropped handle to null", e)
	}
	if h := c.srv.ActiveScheduleHandle(); h != nil {
		t.Errorf("ActiveScheduleHandle %x, want null", h)
	}
}

// The threshold is checked only when the selection has the event, as
// matter.js installs the check only then.
func TestLocalTemperatureChangeThresholdWithoutTheEvent(t *testing.T) {
	t.Parallel()
	zero := int16(0)
	srv := mustNew(t, configBase(featAutoTEVT|tdef.FeatureLocalTemperatureNotExposed, func(cfg *thermo.ThermostatConfig) { cfg.LocalTemperatureChangeThreshold = &zero }))
	if err := srv.SetLocalTemperatureChangeThreshold(-5); err != nil {
		t.Errorf("SetLocalTemperatureChangeThreshold under LTNE: %v, want accepted", err)
	}
}

// The host's SetAttributes of Occupancy emits OccupancyChange as SetOccupied.
func TestOccupancyChangeFromSetAttributes(t *testing.T) {
	t.Parallel()
	c := onlineEvents(t, fullConfig())
	c.record()
	if err := c.srv.SetAttributes(context.Background(), specbase.Values{tdef.AttrOccupancy: uint8(0)}); err != nil {
		t.Fatal(err)
	}
	got := c.rec.take()
	wantIDs(t, got, uint32(tdef.EventOccupancyChange))
	if e := got[0].data.(tdef.OccupancyChangeEvent); *e.PreviousOccupancy != tdef.OccupancyOccupied || e.CurrentOccupancy != 0 {
		t.Errorf("event %+v", e)
	}
}
