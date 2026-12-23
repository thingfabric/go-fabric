// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package boolcfg_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/contract"
)

// TestServerHandlesItsTestEventTriggers: the server takes its two
// triggers with any endpoint bits
// (BooleanStateConfigurationTestEventTriggerHandler.cpp:24-32 at
// 043d5633): SensorTrigger raises the enabled alarms, SensorUntrigger
// clears them; any other trigger is not its own.
func TestServerHandlesItsTestEventTriggers(t *testing.T) {
	t.Parallel()
	cfg := full(nil)
	cfg.AlarmsEnabled = def.AlarmModeVisual
	srv, em := newServer(t, cfg)
	ctx := context.Background()
	if err := srv.HandleTestEventTrigger(ctx, boolcfg.TriggerSensorTrigger|0x0000_0007_0000_0000); err != nil {
		t.Fatalf("SensorTrigger: %v", err)
	}
	if v := read(t, srv, def.AttrAlarmsActive); v != uint8(def.AlarmModeVisual) {
		t.Errorf("AlarmsActive after SensorTrigger = %v", v)
	}
	if err := srv.HandleTestEventTrigger(ctx, boolcfg.TriggerSensorUntrigger); err != nil {
		t.Fatalf("SensorUntrigger: %v", err)
	}
	if v := read(t, srv, def.AttrAlarmsActive); v != uint8(0) {
		t.Errorf("AlarmsActive after SensorUntrigger = %v", v)
	}
	if evs := em.take(); len(evs) != 2 {
		t.Errorf("events %+v", evs)
	}
	for _, other := range []uint64{0, 3, boolcfg.TriggerSensorTrigger + 2} {
		if err := srv.HandleTestEventTrigger(ctx, other); !errors.Is(err, contract.ErrUnknownTestEventTrigger) {
			t.Errorf("trigger 0x%X: %v, want ErrUnknownTestEventTrigger", other, err)
		}
	}
}
