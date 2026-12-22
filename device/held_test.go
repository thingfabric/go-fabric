// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/datatype"
)

// nullSink is a Thermostat Sink that takes every change.
type nullSink struct{}

func (nullSink) SetSystemMode(context.Context, thermostatdef.SystemModeEnum) error { return nil }

func (nullSink) SetSetpoint(context.Context, datatype.AttributeID, int16, []thermostatdef.SetpointChange) error {
	return nil
}

func (nullSink) SetTemperatureSetpointHold(context.Context, thermostatdef.TemperatureSetpointHoldEnum) error {
	return nil
}

// TestHoldsAttribute: the device holds an attribute of a server it built
// itself unless a declared host port takes the attribute's writes; a host
// server's attributes and a cluster it does not mount are not its own
// (R2-P2-store-04).
func TestHoldsAttribute(t *testing.T) {
	t.Parallel()
	heat := thermostatdef.Declare{Features: thermostatdef.FeatureHeating}
	held, err := NewThermostat(context.Background(), testOptions("held"), heat)
	if err != nil {
		t.Fatal(err)
	}
	sinkDecl := heat
	sinkDecl.Sink = nullSink{}
	sunk, err := NewThermostat(context.Background(), testOptions("sunk"), sinkDecl)
	if err != nil {
		t.Fatal(err)
	}
	hosted, err := NewOnOffLight(context.Background(), testOptions("hosted"), HostServer(&hostServer{id: uint32(onoffdef.ClusterID)}))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		d       *Device
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		want    bool
	}{
		"setpoint without a Sink":   {held.Device, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint, true},
		"setpoint with a Sink":      {sunk.Device, thermostatdef.ClusterID, thermostatdef.AttrOccupiedHeatingSetpoint, false},
		"SystemMode with a Sink":    {sunk.Device, thermostatdef.ClusterID, thermostatdef.AttrSystemMode, false},
		"limit with a Sink":         {sunk.Device, thermostatdef.ClusterID, thermostatdef.AttrMinHeatSetpointLimit, true},
		"a host server's":           {hosted.Device, onoffdef.ClusterID, onoffdef.AttrStartUpOnOff, false},
		"a cluster it never mounts": {held.Device, onoffdef.ClusterID, onoffdef.AttrStartUpOnOff, false},
	} {
		if got := tc.d.HoldsAttribute(tc.cluster, tc.attr); got != tc.want {
			t.Errorf("%s: HoldsAttribute %v, want %v", name, got, tc.want)
		}
	}
}
