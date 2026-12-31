// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thermo_test

import (
	"bytes"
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
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestSchedulesFromTheDevice: the device's schedules — configured or
// stored by SetSchedules — are the host's authoritative replace
// (BD-Thermostat-HostSchedules): held to matter.js's content rules
// (#validateScheduleWriteRequest and #validateScheduleTransitions,
// ThermostatServer.ts:2666-2975 at 2fc8945be) and normalised — a null
// handle gets one, a null BuiltIn takes the stored schedule's or false
// (:3001-3022) — while matter.js's lifecycle rules of a Matter write do
// not apply: a handle the device never issued is a new schedule, a
// schedule may arrive built in, a built-in schedule may be dropped, and a
// dropped active schedule is cleared (as the start clears a dangling
// handle, :343-356). A repeated handle and a configuration without a
// schedule type are refused; the setters do not call the port and report
// as the host's change.
func TestSchedulesFromTheDevice(t *testing.T) {
	t.Parallel()
	noHandle := builtInSchedule(0x01)
	noHandle.ScheduleHandle, noHandle.BuiltIn = spec.NullOf[[]byte](), spec.NullOf[bool]()
	srv := newMSCH(t, mschConfig(withSchedules(noHandle)))
	if got := srv.Schedules(); len(got) != 1 || len(got[0].ScheduleHandle.Value) != 16 || got[0].BuiltIn.Null || got[0].BuiltIn.Value {
		t.Errorf("schedules %+v, want a generated handle and BuiltIn false", got)
	}
	newBuiltIn := builtInSchedule(0x01)
	newBuiltIn.ScheduleHandle = spec.NullOf[[]byte]()
	if got := newMSCH(t, mschConfig(withSchedules(newBuiltIn))).Schedules(); len(got) != 1 || !got[0].BuiltIn.Value {
		t.Errorf("schedules %+v, want the configured built-in schedule", got)
	}
	if _, err := thermo.NewThermostat(mschConfig(withSchedules(builtInSchedule(0x01), builtInSchedule(0x01)))); !errors.Is(err, thermo.ErrSchedules) {
		t.Errorf("a repeated handle: %v, want ErrSchedules", err)
	}
	if _, err := thermo.NewThermostat(mschConfig(func(cfg *thermo.ThermostatConfig) { cfg.ScheduleTypes = nil })); !errors.Is(err, thermo.ErrSchedules) {
		t.Errorf("no schedule type: %v, want ErrSchedules (ScheduleTypes is 1 to 3)", err)
	}

	port := &recordingSchedulePort{setErr: errors.New("must not be called"), commitErr: errors.New("must not be called")}
	removable := builtInSchedule(0x02)
	removable.BuiltIn = spec.NullOf[bool]()
	srv = newMSCH(t, mschConfig(withSchedules(builtInSchedule(0x01), removable), func(cfg *thermo.ThermostatConfig) {
		cfg.SchedulePort, cfg.ActiveScheduleHandle = port, []byte{0x09}
	}))
	if h := srv.ActiveScheduleHandle(); h != nil {
		t.Errorf("an active handle naming no schedule was kept: %x", h)
	}
	if got := srv.Schedules(); len(got) != 2 || got[1].BuiltIn.Null || got[1].BuiltIn.Value {
		t.Errorf("schedules %+v, want the null BuiltIn taken as false", got)
	}
	rec := recordHoldChanges(t, srv)
	if err := srv.SetActiveScheduleHandle(context.Background(), []byte{0x09}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("SetActiveScheduleHandle(09): %v, want specserver.ErrInvalidValue", err)
	}
	if err := srv.SetActiveScheduleHandle(context.Background(), []byte{0x02}); err != nil {
		t.Fatal(err)
	}
	// Dropping the active schedule and the built-in one, adding a schedule
	// with a handle of the host's own: accepted, the active handle cleared.
	if err := srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{builtInSchedule(0x03)}); err != nil {
		t.Fatal(err)
	}
	if h := srv.ActiveScheduleHandle(); h != nil {
		t.Errorf("the dropped active schedule %x is still active", h)
	}
	if got := srv.Schedules(); len(got) != 1 || !bytes.Equal(got[0].ScheduleHandle.Value, []byte{0x03}) || !got[0].BuiltIn.Value {
		t.Errorf("schedules %+v, want the host's built-in schedule 03", got)
	}
	// The second change is one of both, its attributes ascending (contract.Change).
	want := []datatype.AttributeID{tdef.AttrActiveScheduleHandle, tdef.AttrActiveScheduleHandle, tdef.AttrSchedules}
	if got := rec.attrs(contract.OriginHostSet); !slices.Equal(got, want) {
		t.Errorf("reported %v, want %v", got, want)
	}
	if n, m := len(port.activeCalls()), len(port.commitCalls()); n != 0 || m != 0 {
		t.Errorf("the setters called the port %d and %d times", n, m)
	}
	plain := mustServer(thermo.NewThermostat(thermo.DefaultThermostatConfig(versiontest.Profile())))
	if err := plain.SetSchedules(context.Background(), nil); err == nil {
		t.Error("SetSchedules without MSCH succeeded")
	}
}

// TestHostReplaceOfSchedules: the host's replace takes a new schedule
// with a fixed handle of its own, refuses one naming a preset no preset
// carries (a content rule, ThermostatServer.ts:2745-2761 at 2fc8945be)
// and leaves the stored list as it was, and clears the active handle when
// it drops the active schedule.
func TestHostReplaceOfSchedules(t *testing.T) {
	t.Parallel()
	srv := newSchedulesServer(t, schedulesConfig(5, nil))
	fixed := newSchedule(scHandle([]byte("P1")), scBuiltIn(true))
	if err := srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{fixed}); err != nil {
		t.Fatalf("a new schedule with a fixed handle: %v", err)
	}
	if got := srv.Schedules(); len(got) != 1 || !bytes.Equal(got[0].ScheduleHandle.Value, []byte("P1")) || !got[0].BuiltIn.Value {
		t.Fatalf("schedules %+v, want P1, built in", got)
	}
	wantStatusCode(t, srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{fixed, newSchedule(scHandle([]byte("P2")), scPreset(filled(16, 9)))}), contract.StatusConstraintError, "names no preset")
	if got := srv.Schedules(); len(got) != 1 {
		t.Errorf("schedules %+v after a refused replace, want P1 alone", got)
	}
	if err := srv.SetActiveScheduleHandle(context.Background(), []byte("P1")); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetSchedules(context.Background(), []tdef.ScheduleStruct{newSchedule(scHandle([]byte("P2")))}); err != nil {
		t.Fatalf("a replace dropping the active schedule: %v", err)
	}
	if h := srv.ActiveScheduleHandle(); h != nil {
		t.Errorf("ActiveScheduleHandle %x, want null once its schedule is gone", h)
	}
}

// confirmingSchedulePort stands for a device that stores the list a
// commit hands it and confirms it through the host's SetSchedules.
type confirmingSchedulePort struct {
	srv *thermo.ThermostatServer
	err error
}

func (*confirmingSchedulePort) SetActiveSchedule(context.Context, []byte) error { return nil }

func (c *confirmingSchedulePort) CommitSchedules(_ context.Context, list []tdef.ScheduleStruct) error {
	c.err = c.srv.SetSchedules(context.Background(), list)
	return c.err
}

// TestSchedulePortConfirmsACommit: the SchedulePort may confirm the list
// a commit hands it through SetSchedules, the host's replace, new
// schedules with the handles the commit issued.
func TestSchedulePortConfirmsACommit(t *testing.T) {
	port := &confirmingSchedulePort{}
	p := chipThermostat(t, func(cfg *thermo.ThermostatConfig) { cfg.SchedulePort = port })
	port.srv = p.srv
	p.atomic(t, p.pair, beginWrite, schedulesAttribute)
	wantWrite(t, p.chipWrite(t, p.pair, []tdef.ScheduleStruct{chipSchedule()}), contract.StatusSuccess)
	wantCommit(t, p.atomic(t, p.pair, commitWrite, schedulesAttribute), contract.StatusSuccess, contract.StatusSuccess)
	if port.err != nil {
		t.Errorf("the port's SetSchedules: %v", port.err)
	}
	if got := p.srv.Schedules(); len(got) != 1 || len(got[0].ScheduleHandle.Value) != 16 {
		t.Errorf("schedules %+v, want the committed one", got)
	}
}

// TestTypedSetOfSchedules: the typed server's Set takes Schedules and
// ActiveScheduleHandle through the setters; the schedule types and counts
// are the configuration's.
func TestTypedSetOfSchedules(t *testing.T) {
	t.Parallel()
	typed := wrapseam.Wrap[tdef.Server](newMSCH(t, mschConfig(withSchedules(builtInSchedule(0x07)))))
	list := []tdef.ScheduleStruct{builtInSchedule(0x07)}
	list[0].Transitions[0].TransitionTime = 60
	active := []byte{0x07}
	if err := typed.Set(context.Background(), tdef.Patch{Schedules: &list, ActiveScheduleHandle: new(spec.ValueOf(active))}); err != nil {
		t.Fatal(err)
	}
	st := typed.Get(context.Background())
	if len(st.Schedules) != 1 || st.Schedules[0].Transitions[0].TransitionTime != 60 || st.ActiveScheduleHandle == nil || !bytes.Equal(*st.ActiveScheduleHandle, active) {
		t.Errorf("state schedules %+v active %v", st.Schedules, st.ActiveScheduleHandle)
	}
	n := uint8(3)
	if err := typed.Set(context.Background(), tdef.Patch{NumberOfSchedules: &n}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set NumberOfSchedules: %v, want specserver.ErrNotHeld", err)
	}
}
