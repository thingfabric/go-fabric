// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"context"
	"testing"

	acsdef "thingfabric.dev/go-fabric/cluster/spec/ambientcontextsensing"
	dwmdef "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
)

// TestCertWaveDevicesComposeWithoutViolation: the light sensor, the
// pressure sensor, the cooktop with its zone and the network manager join
// the default fleet, and none of their endpoints (nor the hall motion
// sensor with its AmbientContextSensing) breaks its device type.
func TestCertWaveDevicesComposeWithoutViolation(t *testing.T) {
	_, br := startFleetBridge(t)
	topo := br.Topology()
	want := map[datatype.DeviceTypeID]bool{
		device.LightSensorID: false, device.PressureSensorID: false, device.CooktopID: false,
		device.CookSurfaceID: false, device.NetworkInfrastructureManagerID: false, device.OccupancySensorID: false,
	}
	var watched []datatype.EndpointNumber
	eps := topo.Bridged()
	for _, ep := range topo.Bridged() {
		for _, id := range ep.PartIDs {
			if part := topo.FindByID(id); part != nil {
				eps = append(eps, part)
			}
		}
	}
	for _, ep := range eps {
		if _, ok := want[ep.DeviceType]; ok {
			want[ep.DeviceType] = true
			watched = append(watched, ep.ID)
		}
	}
	for dt, seen := range want {
		if !seen {
			t.Errorf("no endpoint of device type 0x%04X", dt)
		}
	}
	for _, v := range endpoint.ValidateDeviceTypes(topo) {
		for _, id := range watched {
			if v.Endpoint == id {
				t.Errorf("device type violation: %s", v)
			}
		}
	}
}

// TestDishwasherModeFailToggle: ModeChange ToggleFailTransition makes
// every ChangeToMode fail with InvalidInMode and a status text, and a
// second toggle lets them through again (TC-DISHM-2.1 steps 5-11).
func TestDishwasherModeFailToggle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFleet(at16)
	if st, _, _ := f.dishwasher.ChangeToMode(ctx, dishwasherLight); st != dwmdef.ModeChangeStatusSuccess {
		t.Fatalf("before the toggle: status %d, want Success", st)
	}
	toggle := pipeCommand{Name: "ModeChange", Device: "DishWasher", Type: "ToggleFailTransition"}
	if err := f.applyPipeCommand(ctx, toggle); err != nil {
		t.Fatal(err)
	}
	st, text, _ := f.dishwasher.ChangeToMode(ctx, dishwasherLight)
	if st != dwmdef.ModeChangeStatusInvalidInMode || text == "" || len(text) > 64 {
		t.Fatalf("after the toggle: status %d text %q, want InvalidInMode with a text of 1..64", st, text)
	}
	if err := f.applyPipeCommand(ctx, toggle); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := f.dishwasher.ChangeToMode(ctx, dishwasherNormal); st != dwmdef.ModeChangeStatusSuccess {
		t.Fatalf("after the second toggle: status %d, want Success", st)
	}
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "ModeChange", Device: "Oven", Type: "ToggleFailTransition"}); err == nil {
		t.Error("a ModeChange for another device was accepted")
	}
}

// TestAmbientPipeCommands: the ACS app-pipe commands reach the hall motion
// sensor's AmbientContextSensing — the supported list, a detection, the
// object count — and SetSensorFusionSupported is refused.
func TestAmbientPipeCommands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFleet(at16)
	if _, err := f.endpoints(ctx); err != nil {
		t.Fatal(err)
	}
	list := []ambientTag{{TypeID: 73, TagID: 3}, {TypeID: 74, TagID: 4}, {TypeID: 75, TagID: 3}}
	for _, cmd := range []pipeCommand{
		{Name: "SetAmbientContextSupport", AmbientContextType: &list},
		{Name: "AddAmbientContextDetect", AmbientContextType: &[]ambientTag{{TypeID: 74, TagID: 4}}},
		{Name: "SetObjectCount", ObjectCount: new(uint16(2))},
	} {
		if err := f.applyPipeCommand(ctx, cmd); err != nil {
			t.Fatalf("%s: %v", cmd.Name, err)
		}
	}
	read := func(id datatype.AttributeID) any {
		v, _ := f.ambient.srv.MatterRead(ctx, id)
		return v
	}
	if v, ok := read(acsdef.AttrAudioContextDetected).(bool); !ok || !v {
		t.Errorf("AudioContextDetected %v, want true after the detection", read(acsdef.AttrAudioContextDetected))
	}
	if v, ok := read(acsdef.AttrObjectCount).(uint16); !ok || v != 2 {
		t.Errorf("ObjectCount %v, want 2", read(acsdef.AttrObjectCount))
	}
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "SetSensorFusionSupported", AmbientContextType: &list}); err == nil {
		t.Error("SetSensorFusionSupported was accepted")
	}
}

// TestSimBorderRouterRevertsAndCommits: the simulated border router keeps
// an active dataset until the fail-safe commits it, and a revert restores
// the one before.
func TestSimBorderRouterRevertsAndCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &simBorderRouter{name: "sim"}
	if on, _ := b.InterfaceEnabled(ctx); on {
		t.Fatal("interface enabled without a dataset")
	}
	one, two := []byte{1}, []byte{2}
	_ = b.SetActiveDataset(ctx, one)
	_ = b.CommitActiveDataset(ctx)
	_ = b.SetActiveDataset(ctx, two)
	_ = b.RevertActiveDataset(ctx)
	if got, _ := b.Dataset(ctx, false); !bytes.Equal(got, one) {
		t.Fatalf("after the revert: %v, want %v", got, one)
	}
	if d, _ := b.Diagnostics(ctx); !d.Role.Attached() {
		t.Errorf("role %q with an active dataset, want an attached one", d.Role)
	}
}

// TestMeasurementScales: the light sensor's and the barometer's values in
// their clusters' units.
func TestMeasurementScales(t *testing.T) {
	t.Parallel()
	for lux, want := range map[float64]uint16{0.5: 0, 1: 1, 10: 10001, 100000: 50001, 1e9: 50001} {
		if got := illuminance(lux); got != want {
			t.Errorf("illuminance(%v) = %d, want %d", lux, got, want)
		}
	}
	for kPa, want := range map[float64]int16{101.3: 1013, 10: pressureMin, 500: pressureMax} {
		if got := pressure(kPa); got != want {
			t.Errorf("pressure(%v) = %d, want %d", kPa, got, want)
		}
	}
}

// TestTimeSyncFullFlag: --timesync-full selects TZ, NTPC and TSC and
// enables their register row; without it the node's default stays.
func TestTimeSyncFullFlag(t *testing.T) {
	t.Parallel()
	if ts := timeSynchronization(flags{}); ts != nil {
		t.Fatalf("no flag: %#v, want the node's default", ts)
	}
	f := flags{matterVersion: "1.6", timeSyncFull: true}
	ts, ok := timeSynchronization(f).(node.TimeSynchronizationFeatures)
	want := timesyncdef.FeatureTimeZone | timesyncdef.FeatureNtpClient | timesyncdef.FeatureTimeSyncClient
	if !ok || ts.Features != want {
		t.Fatalf("--timesync-full: %#v, want features 0x%X", timeSynchronization(f), uint32(want))
	}
	p, err := surfacePolicies(f)
	if err != nil || !p.Extensions.Has(timeSyncRow) {
		t.Fatalf("--timesync-full: extensions %v, %v; want %s", p.Extensions.IDs(), err, timeSyncRow)
	}
}

// TestRootBattery: --camera-sim's root PowerSource serves the Battery
// feature with the root in its EndpointList.
func TestRootBattery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, err := rootBattery(defaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	if fm, _ := srv.MatterRead(ctx, 0xFFFC); fm != uint32(psdef.FeatureBattery) {
		t.Errorf("FeatureMap %v, want Battery", fm)
	}
	if v, _ := srv.MatterRead(ctx, psdef.AttrEndpointList); v == nil {
		t.Error("no EndpointList")
	}
}
