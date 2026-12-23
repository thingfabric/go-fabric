// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package boolcfg_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

func pv[T any](v T) *T { return &v }

// TestTypedBooleanStateConfiguration drives the self-held server through
// its typed server: Set keeps chip's state machine and emits its events,
// the fixed attributes are refused, a host handler replaces
// SuppressAlarm, and OnWrite vetoes a CurrentSensitivityLevel write.
func TestTypedBooleanStateConfiguration(t *testing.T) {
	t.Parallel()
	srv, em := newServer(t, full(nil))
	s := wrapseam.Wrap[def.Server](srv)
	var changed int
	defer s.OnChanged(func(context.Context, def.State, contract.Change) { changed++ })()

	if err := s.Set(context.Background(), def.Patch{CurrentSensitivityLevel: pv(uint8(2)), AlarmsActive: pv(def.AlarmModeVisual)}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.CurrentSensitivityLevel != 2 || st.AlarmsActive != def.AlarmModeVisual {
		t.Errorf("state %+v", st)
	}
	if changed == 0 || len(em.take()) != 1 {
		t.Errorf("changes %d, want the AlarmsStateChanged event", changed)
	}
	// Disabling the visual alarm clears it from AlarmsActive.
	if err := s.Set(context.Background(), def.Patch{AlarmsEnabled: pv(def.AlarmModeAudible)}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.AlarmsActive != 0 || st.AlarmsEnabled != def.AlarmModeAudible {
		t.Errorf("state after disabling %+v", st)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventAlarmsStateChanged {
		t.Errorf("disabling an active alarm emitted %+v", evs)
	}
	// All or nothing: an active alarm that is not enabled is refused.
	if err := s.Set(context.Background(), def.Patch{CurrentSensitivityLevel: pv(uint8(0)), AlarmsActive: pv(def.AlarmModeVisual)}); !errors.Is(err, boolcfg.ErrNotEnabled) || s.Get(context.Background()).CurrentSensitivityLevel != 2 {
		t.Errorf("a refused patch: %v, level %d", err, s.Get(context.Background()).CurrentSensitivityLevel)
	}
	if err := s.Set(context.Background(), def.Patch{SupportedSensitivityLevels: pv(uint8(4))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("SupportedSensitivityLevels: %v", err)
	}

	var seen []def.SuppressAlarmRequest
	if err := s.HandleSuppressAlarm(func(_ context.Context, req def.SuppressAlarmRequest) (struct{}, error) {
		seen = append(seen, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), def.CmdSuppressAlarm, &def.SuppressAlarmRequest{AlarmsToSuppress: def.AlarmModeAudible}); err != nil || len(seen) != 1 {
		t.Errorf("host SuppressAlarm: %v, %v", err, seen)
	}

	if err := s.RecordSensorFault(context.Background(), def.SensorFaultEvent{SensorFault: 1}); err != nil {
		t.Fatal(err)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventSensorFault {
		t.Errorf("events %+v", evs)
	}

	refusal := errors.New("not now")
	if err := s.OnWrite(func(context.Context, def.State, datatype.AttributeID) error { return refusal }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrCurrentSensitivityLevel, uint64(1)); !errors.Is(err, refusal) || s.Get(context.Background()).CurrentSensitivityLevel != 2 {
		t.Errorf("a vetoed write: %v, level %d", err, s.Get(context.Background()).CurrentSensitivityLevel)
	}
}
