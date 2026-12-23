// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
)

// TestDemoThermostatSchedulesAreGated: the demo thermostat serves
// MatterScheduleConfiguration only with --thermostat-schedules — the host's
// flag, off by default (issue #273), the thermostat's own switch since
// matter.js released the feature — and with it the built-in week program is
// stored and active, and SetActiveScheduleRequest switches to it through
// the thermostat's SchedulePort.
func TestDemoThermostatSchedulesAreGated(t *testing.T) {
	t.Parallel()
	opts := device.Options{StableKey: device.StringKey("demo-thermostat"), Name: "Thermostat"}
	plain, err := newDemoThermostat("Thermostat").device(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if fm, _ := plain.Thermostat().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm.(uint32)&uint32(thermostatdef.FeatureMatterScheduleConfiguration) != 0 {
		t.Errorf("FeatureMap 0x%X serves MSCH without the flag", fm)
	}

	gated := newDemoThermostat("Thermostat")
	gated.schedules = true
	d, err := gated.device(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := d.Thermostat()
	st := srv.Get(t.Context())
	if len(st.Schedules) != 1 || st.ActiveScheduleHandle == nil || !bytes.Equal(*st.ActiveScheduleHandle, weekdaysHandle) {
		t.Fatalf("schedules %+v active %v, want the active built-in week program", st.Schedules, st.ActiveScheduleHandle)
	}
	ctx := im.WithCommandPath(context.Background(), im.ConcreteCommandPath{Endpoint: 1, Cluster: thermostatdef.ClusterID, Command: thermostatdef.CmdSetActiveScheduleRequest})
	if _, err := srv.Underlying().MatterInvoke(ctx, thermostatdef.CmdSetActiveScheduleRequest, thermostatdef.SetActiveScheduleRequestRequest{ScheduleHandle: weekdaysHandle}); err != nil {
		t.Errorf("SetActiveScheduleRequest: %v", err)
	}
}
