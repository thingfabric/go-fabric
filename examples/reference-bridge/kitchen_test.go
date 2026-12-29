// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	dishwasheralarm "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	laundrydryercontrols "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	laundrywashercontrols "thingfabric.dev/go-fabric/cluster/spec/laundrywashercontrols"
	operationalstate "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovencavityoperationalstate "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	refrigeratoralarm "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"

	"thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	"thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"

	"thingfabric.dev/go-fabric/cluster/opstate"
	mwo "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// TestOvenHasItsHeatingCavityPart: the Oven's mandatory
// TemperatureControlledCabinet is a part of the oven's endpoint, states the
// Heater condition the Oven requires of a descendant, and serves OvenMode,
// OvenCavityOperationalState and TemperatureControl (TN); the device-type
// validator reports nothing for either endpoint.
func TestOvenHasItsHeatingCavityPart(t *testing.T) {
	if name, _ := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(deviceTypeOven)); name != "Oven" {
		t.Errorf("device type 0x%04X is %q in the snapshot", deviceTypeOven, name)
	}
	_, br := startFleetBridge(t)
	topo := br.Topology()
	oven := mountedEndpoint(t, br, "demo:oven:1")
	if oven.DeviceType != datatype.DeviceTypeID(deviceTypeOven) || len(oven.PartIDs) != 1 {
		t.Fatalf("oven %+v: want an Oven with one part", oven)
	}
	cavity := topo.FindByID(oven.PartIDs[0])
	if cavity == nil || cavity.DeviceType != datatype.DeviceTypeID(deviceTypeTemperatureControlledCabinet) ||
		!slices.Equal(cavity.DeviceConditions, []string{conditionHeater}) {
		t.Fatalf("the oven's part is %+v, want a Heater TemperatureControlledCabinet", cavity)
	}
	for _, v := range endpoint.ValidateDeviceTypes(topo) {
		if v.Endpoint == oven.ID || v.Endpoint == cavity.ID {
			t.Errorf("device type violation: %s", v)
		}
	}
	readMounted(t, oven, 0x0039, 0x0012) // BridgedDeviceBasicInformation UniqueID
	if fm := readMounted(t, cavity, tcdef.ClusterID, spec.AttrFeatureMap); fm != uint32(tcdef.FeatureTemperatureNumber) {
		t.Errorf("cavity TemperatureControl FeatureMap = %v, want TN", fm)
	}
	readMounted(t, cavity, ovenmode.ClusterID, rvcrunmode.AttrCurrentMode)
	if v := readMounted(t, cavity, ovencavityoperationalstate.ClusterID, operationalstate.AttrPhaseList); !slices.Equal(v.([]string), opstate.OvenCavityPhases) {
		t.Errorf("PhaseList %v", v)
	}
	ops := mountedServer(t, cavity, ovencavityoperationalstate.ClusterID)
	if _, err := ops.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), operationalstate.CmdStart, nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := ops.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), operationalstate.AttrOperationalState); v != uint8(opstate.StateRunning) {
		t.Errorf("after Start: %v", v)
	}
}

// TestMicrowaveCooks: the MicrowaveOven serves OperationalState (with
// CountdownTime), MicrowaveOvenMode and MicrowaveOvenControl, and
// SetCookingParameters with StartAfterSetting starts it.
func TestMicrowaveCooks(t *testing.T) {
	_, br := startFleetBridge(t)
	topo := br.Topology()
	mw := mountedEndpoint(t, br, "demo:microwave:1")
	for _, v := range endpoint.ValidateDeviceTypes(topo) {
		if v.Endpoint == mw.ID {
			t.Errorf("device type violation: %s", v)
		}
	}
	readMounted(t, mw, microwaveovenmode.ClusterID, rvcrunmode.AttrCurrentMode)
	readMounted(t, mw, operationalstate.ClusterID, operationalstate.AttrCountdownTime)
	control := mountedServer(t, mw, mwo.ClusterID)
	start, cook := true, uint32(90)
	if _, err := control.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.CmdSetCookingParameters,
		mwo.SetCookingParametersRequest{CookMode: new(microwaveDefrost), CookTime: &cook, StartAfterSetting: &start}); err != nil {
		t.Fatal(err)
	}
	if v := readMounted(t, mw, operationalstate.ClusterID, operationalstate.AttrOperationalState); v != uint8(opstate.StateRunning) {
		t.Errorf("OperationalState %v", v)
	}
	if v := readMounted(t, mw, microwaveovenmode.ClusterID, rvcrunmode.AttrCurrentMode); v != microwaveDefrost {
		t.Errorf("CurrentMode %v", v)
	}
	if v, _ := control.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrCookTime); v != cook {
		t.Errorf("CookTime %v", v)
	}
	// Running: a second SetCookingParameters is INVALID_IN_STATE.
	if _, err := control.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.CmdSetCookingParameters, mwo.SetCookingParametersRequest{}); err == nil {
		t.Error("SetCookingParameters while running accepted")
	}
	if _, err := control.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.CmdAddMoreTime, mwo.AddMoreTimeRequest{TimeToAdd: 30}); err != nil {
		t.Fatal(err)
	}
	if v, _ := control.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwo.AttrCookTime); v != cook+30 {
		t.Errorf("CookTime after AddMoreTime %v", v)
	}
}

// TestKitchenAlarmsAndControls: the dishwasher serves DishwasherAlarm, the
// fridge RefrigeratorAlarm (driven by CHIP's SetRefrigeratorDoorStatus),
// the washer LaundryWasherControls and the dryer LaundryDryerControls.
func TestKitchenAlarmsAndControls(t *testing.T) {
	f, br := startFleetBridge(t)
	topo := br.Topology()
	dish := mountedEndpoint(t, br, "demo:dishwasher:1")
	if v := readMounted(t, dish, dishwasheralarm.ClusterID, dishwasheralarm.AttrSupported); v != uint32(dishwasherAlarms) {
		t.Errorf("DishwasherAlarm Supported %v", v)
	}
	washer := mountedEndpoint(t, br, "demo:washer:1")
	readMounted(t, washer, laundrywashercontrols.ClusterID, 0x0000) // SpinSpeeds
	dryer := mountedEndpoint(t, br, "demo:dryer:1")
	readMounted(t, dryer, laundrydryercontrols.ClusterID, 0x0001) // SelectedDrynessLevel
	fridge := mountedEndpoint(t, br, "demo:fridge:1")
	for _, ep := range []*endpoint.Endpoint{dish, washer, dryer, fridge} {
		for _, v := range endpoint.ValidateDeviceTypes(topo) {
			if v.Endpoint == ep.ID {
				t.Errorf("device type violation: %s", v)
			}
		}
	}
	one, zero := uint8(1), uint8(0)
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "SetRefrigeratorDoorStatus", EndpointID: fridge.ID, DoorOpen: &one}); err != nil {
		t.Fatal(err)
	}
	if v := readMounted(t, fridge, refrigeratoralarm.ClusterID, dishwasheralarm.AttrState); v != uint32(fridgeDoorOpen) {
		t.Errorf("State after the door opened %v", v)
	}
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "SetRefrigeratorDoorStatus", EndpointID: fridge.ID, DoorOpen: &zero}); err != nil {
		t.Fatal(err)
	}
	if st, mask := readMounted(t, fridge, refrigeratoralarm.ClusterID, dishwasheralarm.AttrState), readMounted(t, fridge, refrigeratoralarm.ClusterID, dishwasheralarm.AttrMask); st != uint32(0) || mask != uint32(0) {
		t.Errorf("after the door closed: State %v Mask %v", st, mask)
	}
	if err := f.applyPipeCommand(t.Context(), pipeCommand{Name: "SetRefrigeratorDoorStatus"}); err == nil {
		t.Error("SetRefrigeratorDoorStatus without DoorOpen applied")
	}
}
