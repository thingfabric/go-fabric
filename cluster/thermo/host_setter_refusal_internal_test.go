// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestInboundSetpointReconcileRefusalIsErrSetpoints: a host setpoint the
// reconcile cannot fit is an error wrapping ErrSetpoints, and the
// setpoints stay. From a state the constructor and the writes accept the
// reconcile always fits (MaxHeat is at most MaxCool minus the deadband,
// violation's rule), so the test widens the deadband behind the server's
// back to reach the refusal.
func TestInboundSetpointReconcileRefusalIsErrSetpoints(t *testing.T) {
	t.Parallel()
	srv := mustServer(NewThermostat(DefaultThermostatConfig(versiontest.Profile())))
	if srv.features&tdef.FeatureAutoMode == 0 {
		t.Fatal("the default configuration has no AUTO: no deadband to reconcile")
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	heatBefore, _ := srv.MatterRead(ctx, tdef.AttrOccupiedHeatingSetpoint)
	coolBefore, _ := srv.MatterRead(ctx, tdef.AttrOccupiedCoolingSetpoint)
	srv.mu.Lock()
	srv.setpoints.deadband = 1270 // 12.7 °C: wider than the limits leave room for
	srv.mu.Unlock()
	err := srv.SetOccupiedHeatingSetpoint(context.Background(), int16(srv.setpoints.heat.max))
	if !errors.Is(err, ErrSetpoints) {
		t.Fatalf("SetOccupiedHeatingSetpoint the reconcile cannot fit: %v, want ErrSetpoints", err)
	}
	heat, _ := srv.MatterRead(ctx, tdef.AttrOccupiedHeatingSetpoint)
	cool, _ := srv.MatterRead(ctx, tdef.AttrOccupiedCoolingSetpoint)
	if heat != heatBefore || cool != coolBefore {
		t.Errorf("a refused setpoint moved the setpoints from %v/%v to %v/%v", heatBefore, coolBefore, heat, cool)
	}
}

// TestSetpointHoldOutsideTheEnumIsRefused, for
// SetTemperatureSetpointHold: a value outside TemperatureSetpointHoldEnum
// is specserver.ErrInvalidValue (where the attribute is served) and
// changes nothing.
func TestSetpointHoldOutsideTheEnumIsRefused(t *testing.T) {
	t.Parallel()
	cfg := DefaultThermostatConfig(versiontest.Profile())
	off := tdef.TemperatureSetpointHoldSetpointHoldOff
	cfg.TemperatureSetpointHold = &off
	srv := mustServer(NewThermostat(cfg))
	if err := srv.SetTemperatureSetpointHold(context.Background(), 1); err != nil {
		t.Fatalf("SetTemperatureSetpointHold(1) served: %v", err)
	}
	if err := srv.SetTemperatureSetpointHold(context.Background(), 2); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("SetTemperatureSetpointHold(2): %v, want ErrInvalidValue", err)
	}
	if srv.hold != 1 {
		t.Errorf("a refused hold changed TemperatureSetpointHold to %d", srv.hold)
	}
}

// TestLocalTemperatureIsACopy: a host that reuses the variable it handed
// over does not change the attribute behind the server's back.
func TestLocalTemperatureIsACopy(t *testing.T) {
	t.Parallel()
	srv := mustServer(NewThermostat(DefaultThermostatConfig(versiontest.Profile())))
	v := int16(2100)
	if err := srv.SetLocalTemperature(context.Background(), &v); err != nil {
		t.Fatal(err)
	}
	v = 1500
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if got, _ := srv.MatterRead(ctx, tdef.AttrLocalTemperature); got != int16(2100) {
		t.Errorf("LocalTemperature %v, want 2100", got)
	}
}
