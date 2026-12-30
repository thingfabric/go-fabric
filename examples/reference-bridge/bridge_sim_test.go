// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	descriptordef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	tmdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
)

// bridgeSimCommands are the five backchannel names
// (packages/testing/src/device/backchannel.ts:164-171 at 2fc8945be).
var bridgeSimCommands = []string{
	"toggleBridgedLights", "warmBridgedTemperatureSensors", "renameBridgedLights", "addBridgedLight", "removeBridgedLight",
}

// TestBridgeSimFlag: with --bridge-sim the node bridges matter.js's bridge
// test instance's devices after every other device
// (BridgeTestInstance.ts:148-172 at 2fc8945be). They mount free of
// device-type violations — the composed sensors tell each other apart by
// their CommonNumberTag (:306-317); the composed
// device lists Bridged Node and then Power Source (:330-335), its sensors are its own
// PartsList and carry no BridgedDeviceBasicInformation, its PowerSource
// names the three endpoints; each app-pipe command moves the state it
// names (:205-261), add and remove are no-ops when already done, and every
// command is refused without the flag.
func TestBridgeSimFlag(t *testing.T) {
	plain := newFleet(at16)
	for _, name := range bridgeSimCommands {
		err := plain.applyPipeCommand(t.Context(), pipeCommand{Name: name})
		if err == nil || !strings.Contains(err.Error(), "--bridge-sim") {
			t.Errorf("%s without --bridge-sim: %v, want a refusal naming the flag", name, err)
		}
	}

	f := newFleet(at16)
	sim, err := newDemoBridgeSim(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	f.bridgeSim = sim
	n := testNode(t, f, filepath.Join(t.TempDir(), "bridgesim.db"))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sim.numberPowerSource(ctx); err != nil {
		t.Fatal(err)
	}
	br := n.Bridge()
	byID := func(id datatype.EndpointNumber) *endpoint.Endpoint {
		for _, ep := range br.Topology().Endpoints {
			if ep != nil && ep.ID == id {
				return ep
			}
		}
		return nil
	}
	number := func(d *device.Device) datatype.EndpointNumber {
		t.Helper()
		no, ok := d.EndpointNumber()
		if !ok {
			t.Fatalf("%s has no endpoint number", d.Spec().StableKey)
		}
		return no
	}

	// The composition: every simulated endpoint after the daemon's own.
	light1 := mountedEndpoint(t, br, "demo:bridgesim-light1:1")
	for _, ep := range br.Topology().Endpoints {
		if ep != nil && ep.ID > light1.ID && !ep.Part && !strings.HasPrefix(ep.SourceKey.String(), "demo:bridgesim-") {
			t.Errorf("endpoint %d (%s) after the simulated bridge's first: the simulation must come last", ep.ID, ep.SourceKey)
		}
	}
	composed := byID(number(sim.composed.Device))
	partNos := []datatype.EndpointNumber{number(sim.sensors[2].Device), number(sim.sensors[3].Device)}
	for _, v := range endpoint.ValidateDeviceTypes(br.Topology()) {
		if v.Endpoint < light1.ID {
			continue
		}
		t.Errorf("device type violation: %s", v)
	}
	types := readMounted(t, composed, descriptordef.ClusterID, descriptordef.AttrDeviceTypeList).([]descriptordef.DeviceTypeStruct)
	ids := make([]uint32, 0, len(types))
	for _, dt := range types {
		ids = append(ids, uint32(dt.DeviceType))
	}
	if !slices.Equal(ids, []uint32{uint32(device.BridgedNodeID), uint32(device.PowerSourceID)}) || types[0].Revision != 3 || types[1].Revision != 1 {
		t.Errorf("composed DeviceTypeList %+v, want Bridged Node 0x0013 rev 3 and Power Source 0x0011 rev 1 (:330-335)", types)
	}
	if parts := readMounted(t, composed, descriptordef.ClusterID, descriptordef.AttrPartsList); !slices.Equal(parts.([]datatype.EndpointNumber), partNos) {
		t.Errorf("composed PartsList %v, want its two sensors %v", parts, partNos)
	}
	for _, no := range partNos {
		part := byID(no)
		if !part.Part || part.DeviceType != device.TemperatureSensorID {
			t.Errorf("composed part %d: part %v, device type 0x%04X", no, part.Part, part.DeviceType)
		}
		for _, srv := range endpoint.ClusterServers(part) {
			if srv.MatterDescribe().ID == bdbidef.ClusterID {
				t.Errorf("composed part %d serves BridgedDeviceBasicInformation (:159-161)", no)
			}
		}
	}
	for i, no := range partNos {
		tags, _ := readMounted(t, byID(no), descriptordef.ClusterID, descriptordef.AttrTagList).([]descriptordef.Semtag)
		if len(tags) != 1 || tags[0].NamespaceId != descriptordef.NamespaceCommonNumber || tags[0].Tag != uint8(i+1) || !tags[0].MfgCode.Null {
			t.Errorf("composed part %d TagList %+v, want CommonNumberTag %d (:306-317)", no, tags, i+1)
		}
	}
	if got := readMounted(t, composed, psdef.ClusterID, psdef.AttrEndpointList); !slices.Equal(got.([]datatype.EndpointNumber), append([]datatype.EndpointNumber{composed.ID}, partNos...)) {
		t.Errorf("composed EndpointList %v, want %d and its parts %v (:344-348)", got, composed.ID, partNos)
	}
	if got := sim.composed.PowerSource().Get(ctx); got.BatChargeLevel != psdef.BatChargeLevelOk || got.Description != "Battery" {
		t.Errorf("composed PowerSource BatChargeLevel %v, Description %q", got.BatChargeLevel, got.Description)
	}
	if label := readMounted(t, composed, bdbidef.ClusterID, bdbidef.AttrNodeLabel); label != bridgeSimComposedLabel {
		t.Errorf("composed NodeLabel %v", label)
	}

	// toggleBridgedLights: Light 1 only; Light 2 is not there yet.
	on := sim.light1.light.isOn(ctx)
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "toggleBridgedLights"}); err != nil {
		t.Fatal(err)
	}
	if got := readMounted(t, light1, onoffdef.ClusterID, onoffdef.AttrOnOff); got != !on {
		t.Errorf("Light 1 OnOff %v after the toggle, want %v", got, !on)
	}
	for _, l := range sim.actionLights {
		if l.OnOff().Get(ctx).OnOff {
			t.Errorf("%s toggled", l.Spec().FriendlyName)
		}
	}

	// warmBridgedTemperatureSensors: each of the four one degree up.
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "warmBridgedTemperatureSensors"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range sim.sensors {
		got := readMounted(t, byID(number(s.Device)), tmdef.ClusterID, tmdef.AttrMeasuredValue)
		if v, ok := got.(int16); !ok || v != 200 {
			t.Errorf("sensor %d MeasuredValue %#v after the warm, want 200", number(s.Device), got)
		}
	}

	// renameBridgedLights: "Light 1b".
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "renameBridgedLights"}); err != nil {
		t.Fatal(err)
	}
	if got := readMounted(t, byID(light1.ID), bdbidef.ClusterID, bdbidef.AttrNodeLabel); got != "Light 1b" {
		t.Errorf("Light 1 NodeLabel %v after the rename", got)
	}

	// addBridgedLight: a fresh number, named by the root and the
	// Aggregator; a second add changes nothing.
	for range 2 {
		if err := f.applyPipeCommand(ctx, pipeCommand{Name: "addBridgedLight"}); err != nil {
			t.Fatal(err)
		}
	}
	light2 := number(sim.light2.dev.Device)
	for _, ep := range br.Topology().Endpoints {
		if ep != nil && ep.ID != light2 && ep.ID >= light2 {
			t.Errorf("Light 2 at %d, but endpoint %d exists: the added light takes a number no device had", light2, ep.ID)
		}
	}
	for _, at := range []datatype.EndpointNumber{0, 1} {
		if parts := readMounted(t, byID(at), descriptordef.ClusterID, descriptordef.AttrPartsList).([]datatype.EndpointNumber); !slices.Contains(parts, light2) {
			t.Errorf("endpoint %d PartsList %v lacks the added light %d", at, parts, light2)
		}
	}

	// removeBridgedLight: Light 1 gone from the topology and both
	// PartsLists; a second remove changes nothing; Light 2 stays.
	for range 2 {
		if err := f.applyPipeCommand(ctx, pipeCommand{Name: "removeBridgedLight"}); err != nil {
			t.Fatal(err)
		}
	}
	if byID(light1.ID) != nil {
		t.Errorf("Light 1 (%d) still in the topology after the remove", light1.ID)
	}
	for _, at := range []datatype.EndpointNumber{0, 1} {
		if parts := readMounted(t, byID(at), descriptordef.ClusterID, descriptordef.AttrPartsList).([]datatype.EndpointNumber); slices.Contains(parts, light1.ID) || !slices.Contains(parts, light2) {
			t.Errorf("endpoint %d PartsList %v after the remove: want %d gone, %d kept", at, parts, light1.ID, light2)
		}
	}

	// The toggle now reaches Light 2 alone.
	if err := f.applyPipeCommand(ctx, pipeCommand{Name: "toggleBridgedLights"}); err != nil {
		t.Fatal(err)
	}
	if !sim.light2.light.isOn(ctx) {
		t.Error("Light 2 not toggled on")
	}
}
