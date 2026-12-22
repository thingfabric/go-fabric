// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTypedSetRules: every rule of the host's Set — the served attributes,
// the sensitivity bound, AlarmsEnabled within AlarmsSupported, AlarmsSuppressed
// within AlarmsActive — refuses before anything is stored; the fixed
// attributes accept their own value; SensorFault goes out as its event.
func TestTypedSetRules(t *testing.T) {
	t.Parallel()
	srv, em := newServer(t, full(nil))
	s := wrapseam.Wrap[def.Server](srv)
	if err := srv.SetAttributes(context.Background(), specbase.Values{0x7F: uint8(1)}); !errors.Is(err, specserver.ErrNotServed) {
		t.Errorf("an unserved attribute: %v", err)
	}
	if err := s.Set(context.Background(), def.Patch{CurrentSensitivityLevel: pv(uint8(3))}); !errors.Is(err, boolcfg.ErrInvalidConfig) {
		t.Errorf("CurrentSensitivityLevel 3 of 3: %v", err)
	}
	if err := s.Set(context.Background(), def.Patch{DefaultSensitivityLevel: pv(uint8(1)), AlarmsSupported: pv(def.AlarmModeVisual | def.AlarmModeAudible)}); err != nil {
		t.Errorf("the fixed attributes' own values: %v", err)
	}
	if err := s.Set(context.Background(), def.Patch{DefaultSensitivityLevel: pv(uint8(2))}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("DefaultSensitivityLevel 2: %v", err)
	}

	em.take()
	if err := s.Set(context.Background(), def.Patch{AlarmsActive: pv(def.AlarmModeVisual), AlarmsSuppressed: pv(def.AlarmModeVisual)}); err != nil {
		t.Fatal(err)
	}
	if st := s.Get(context.Background()); st.AlarmsActive != def.AlarmModeVisual || st.AlarmsSuppressed != def.AlarmModeVisual {
		t.Errorf("state %+v", st)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventAlarmsStateChanged {
		t.Errorf("events %+v", evs)
	}
	if err := s.Set(context.Background(), def.Patch{AlarmsActive: pv(def.AlarmModeAudible)}); !errors.Is(err, boolcfg.ErrInvalidConfig) {
		t.Errorf("AlarmsSuppressed outside AlarmsActive: %v", err)
	}
	if err := s.Set(context.Background(), def.Patch{SensorFault: pv(def.SensorFaultBitmap(1))}); err != nil {
		t.Fatal(err)
	}
	if evs := em.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventSensorFault {
		t.Errorf("SensorFault events %+v", evs)
	}

	narrow := full(nil)
	narrow.AlarmsSupported, narrow.AlarmsEnabled = def.AlarmModeVisual, def.AlarmModeVisual
	srv2, _ := newServer(t, narrow)
	if err := wrapseam.Wrap[def.Server](srv2).Set(context.Background(), def.Patch{AlarmsEnabled: pv(def.AlarmModeAudible)}); !errors.Is(err, boolcfg.ErrInvalidConfig) {
		t.Errorf("AlarmsEnabled outside AlarmsSupported: %v", err)
	}
}
