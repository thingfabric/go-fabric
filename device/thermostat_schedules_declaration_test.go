// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device_test

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/surface"
)

// switchingPort is a thermostatdef.SchedulePort that records the active
// schedules it is told.
type switchingPort struct{ active [][]byte }

func (p *switchingPort) SetActiveSchedule(_ context.Context, handle []byte) error {
	p.active = append(p.active, handle)
	return nil
}

func (*switchingPort) CommitSchedules(context.Context, []thermostatdef.ScheduleStruct) error {
	return nil
}

// TestThermostatDeclaresSchedules: a declaration with the
// MatterScheduleConfiguration feature takes the schedule types, counts,
// schedules and active handle from its Initial and its SchedulePort from
// the port field; a SetActiveScheduleRequest reaches the port.
func TestThermostatDeclaresSchedules(t *testing.T) {
	t.Parallel()
	types := []thermostatdef.ScheduleTypeStruct{{SystemMode: thermostatdef.SystemModeHeat, NumberOfSchedules: 1, ScheduleTypeFeatures: thermostatdef.ScheduleTypeFeaturesSupportsSetpoints}}
	heat := int16(2000)
	schedules := []thermostatdef.ScheduleStruct{{
		ScheduleHandle: spec.ValueOf([]byte{0x01}), SystemMode: thermostatdef.SystemModeHeat,
		Transitions: []thermostatdef.ScheduleTransitionStruct{{DayOfWeek: thermostatdef.ScheduleDayOfWeekMonday, HeatingSetpoint: &heat}},
		BuiltIn:     spec.NullOf[bool](),
	}}
	one, transitions := uint8(1), uint8(4)
	port := &switchingPort{}
	// MSCH needs no extension: matter.js released it (matter.js #5044).
	d, err := device.NewThermostat(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("thermo-msch"), Name: "thermo"}, thermostatdef.Declare{
		Features: thermostatdef.FeatureHeating | thermostatdef.FeatureMatterScheduleConfiguration,
		Initial: thermostatdef.Patch{
			ScheduleTypes: &types, NumberOfSchedules: &one, NumberOfScheduleTransitions: &transitions, Schedules: &schedules,
		},
		SchedulePort: port,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Thermostat()
	st := srv.Get(context.Background())
	if len(st.Schedules) != 1 || st.Schedules[0].BuiltIn.Null || st.Schedules[0].BuiltIn.Value {
		t.Fatalf("schedules %+v, want the declared one, its null BuiltIn false", st.Schedules)
	}
	ctx := im.WithCommandPath(context.Background(), im.ConcreteCommandPath{Endpoint: 1, Cluster: thermostatdef.ClusterID, Command: thermostatdef.CmdSetActiveScheduleRequest})
	if _, err := srv.Underlying().MatterInvoke(ctx, thermostatdef.CmdSetActiveScheduleRequest, thermostatdef.SetActiveScheduleRequestRequest{ScheduleHandle: []byte{0x01}}); err != nil {
		t.Fatal(err)
	}
	if len(port.active) != 1 || !bytes.Equal(port.active[0], []byte{0x01}) {
		t.Errorf("port calls %v, want [01]", port.active)
	}
}
