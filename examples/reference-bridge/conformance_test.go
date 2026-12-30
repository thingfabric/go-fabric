// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	valveconfigurationandcontrol "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/cluster/spec/waterheatermode"

	"thingfabric.dev/go-fabric/device"

	"thingfabric.dev/go-fabric/cluster/onoff"
	eprefdef "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	mtriddef "thingfabric.dev/go-fabric/cluster/spec/meteridentification"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	whmdef "thingfabric.dev/go-fabric/cluster/spec/waterheatermanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/parity"
)

// TestBridgedEndpointsMeetTheirDeviceTypeConformance holds every bridged
// endpoint of the fleet against the device type it advertises.
//
// Two checks, from two sources. The mandatory server-cluster set is read
// from the matter.js schema snapshot the module embeds (parity/schema.json,
// requirement conformance "M"), so a regeneration moves the bar without
// an edit here. The requirement list this test reads there holds no
// features, so the one feature requirement a bridge of lights meets is
// pinned from the element file itself: OnOffLight and OnOffPlugInUnit
// require the OnOff LIGHTING feature (LT, matter.js
// packages/model/src/standard/elements/on-off-light.element.ts:28-29;
// OnOff, on-off-plug-in-unit.element.ts:28-29), and with it the LT attributes
// (GlobalSceneControl to StartUpOnOff, on-off.element.ts:30-36) and commands
// (OffWithEffect to OnWithTimedOff, on-off.element.ts:41-55).
//
// The example is what a host copies. An endpoint that advertises a device
// type and serves less than that type mandates is the drift the onoff
// package documents as the shape a controller can end a commissioning
// over — and a copied one ships it.
func TestBridgedEndpointsMeetTheirDeviceTypeConformance(t *testing.T) {
	_, br := startFleetBridge(t)
	topology := br.Topology()
	if topology == nil {
		t.Fatal("bridge has no topology after Start")
	}
	mandatory := mandatoryServerClusters(t)

	checked := 0
	for _, ep := range topology.Endpoints {
		if ep == nil || ep.IsRoot() || ep.IsAggregator() {
			continue
		}
		checked++
		servers := endpoint.ClusterServers(ep)
		mounted := make([]uint32, 0, len(servers))
		for _, srv := range servers {
			mounted = append(mounted, uint32(srv.MatterDescribe().ID))
		}
		deviceType := uint32(ep.DeviceType)
		name, _ := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(deviceType))
		want, known := mandatory[deviceType]
		if !known {
			t.Errorf("%s (endpoint %d) advertises device type %#06x, which the schema snapshot does not know", ep.SourceKey, ep.ID, deviceType)
			continue
		}
		for _, id := range want {
			if !slices.Contains(mounted, id) {
				clusterName, _ := versiontest.Profile().ClusterName(datatype.ClusterID(id))
				t.Errorf("%s (endpoint %d, %s %#06x) does not mount %s (%#06x), which the device type marks mandatory",
					ep.SourceKey, ep.ID, name, deviceType, clusterName, id)
			}
		}
		if deviceType == uint32(device.OnOffLightID) || deviceType == uint32(device.OnOffPlugInUnitID) {
			assertOnOffLighting(t, ep, servers)
		}
	}
	if checked == 0 {
		t.Fatal("the fleet mounted no bridged endpoint — nothing was checked")
	}
}

// assertOnOffLighting requires the OnOff server on ep to advertise the LT
// feature and to list the attributes and commands LT makes mandatory.
func assertOnOffLighting(t *testing.T, ep *endpoint.Endpoint, servers []contract.ClusterServer) {
	t.Helper()
	for _, srv := range servers {
		if srv.MatterDescribe().ID != onoffdef.ClusterID {
			continue
		}
		raw, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
		fm, isU32 := raw.(uint32)
		if !ok || !isU32 || fm&uint32(onoffdef.FeatureLighting) == 0 {
			t.Errorf("%s (endpoint %d): OnOff FeatureMap = %v, want the LT bit (%#x) set — the device type mandates the LIGHTING feature",
				ep.SourceKey, ep.ID, raw, uint32(onoffdef.FeatureLighting))
		}
		{
			lister := srv
			for _, id := range onoff.LightingAttributes(versiontest.Profile()) {
				if !slices.Contains(lister.MatterDescribe().Attributes, id) {
					t.Errorf("%s (endpoint %d): OnOff attribute %#06x is missing from the attribute list (LT)", ep.SourceKey, ep.ID, id)
				}
			}
		}
		{
			cmds := srv
			for _, id := range onoff.LightingCommands(versiontest.Profile()) {
				if !slices.Contains(cmds.MatterDescribe().AcceptedCommands, id) {
					t.Errorf("%s (endpoint %d): OnOff command %#04x is missing from AcceptedCommandList (LT)", ep.SourceKey, ep.ID, id)
				}
			}
		}
		return
	}
	t.Errorf("%s (endpoint %d) mounts no OnOff server", ep.SourceKey, ep.ID)
}

// mandatoryServerClusters decodes, per device type, the server clusters the
// matter.js schema snapshot marks conformance "M".
func mandatoryServerClusters(t *testing.T) map[uint32][]uint32 {
	t.Helper()
	var snapshot struct {
		DeviceTypes []struct {
			ID           uint32 `json:"id"`
			Requirements []struct {
				ID          uint32 `json:"id"`
				Element     string `json:"element"`
				Conformance string `json:"conformance"`
			} `json:"requirements"`
		} `json:"deviceTypes"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &snapshot); err != nil {
		t.Fatalf("decode schema snapshot: %v", err)
	}
	out := make(map[uint32][]uint32, len(snapshot.DeviceTypes))
	for _, dt := range snapshot.DeviceTypes {
		ids := []uint32{}
		for _, req := range dt.Requirements {
			if req.Element == "serverCluster" && req.Conformance == "M" {
				ids = append(ids, req.ID)
			}
		}
		out[dt.ID] = ids
	}
	return out
}

// onOffTick is the period of cluster/onoff.Server's two countdowns:
// OnTime and OffWaitTime count tenths of a second (matter.js
// OnOffServer.ts `Time.getPeriodicTimer(…, Millis(100), …)`).
const onOffTick = 100 * time.Millisecond

// testLight builds the desk lamp's device and returns its OnOff server.
func testLight(t *testing.T, name string) (*demoLight, *onoffdef.Server) {
	t.Helper()
	light := newDemoLight(name)
	dev, err := light.device(t.Context(), bridged(at16, name, name))
	if err != nil {
		t.Fatal(err)
	}
	return light, dev.OnOff()
}

// TestOnWithTimedOffCountsDownAndTurnsTheLightOff drives the LT command
// that runs a countdown through the server the light mounts:
// OnWithTimedOff(OnTime=3) turns the light on and, three tenths of a second
// later, off again with OnTime back at 0 — matter.js OnOffServer.ts
// onWithTimedOff / #timedOnTick.
func TestOnWithTimedOffCountsDownAndTurnsTheLightOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		light, srv := testLight(t, "timed")
		var reportedMu sync.Mutex
		var reported [][]datatype.AttributeID
		srv.OnChanged(func(ctx context.Context, _ onoffdef.State, change contract.Change) {
			ids := change.Attributes
			reportedMu.Lock()
			reported = append(reported, ids)
			reportedMu.Unlock()
		})
		if _, err := srv.Underlying().MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOnWithTimedOff,
			onoffdef.OnWithTimedOffRequest{OnTime: 3}); err != nil {
			t.Fatalf("OnWithTimedOff: %v", err)
		}
		if !light.isOn(t.Context()) {
			t.Fatal("OnWithTimedOff left the light off")
		}
		if v, _ := srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); v != uint16(3) {
			t.Fatalf("OnTime right after OnWithTimedOff = %v, want 3", v)
		}
		// OnTime counts down once per tick (3 -> 2 -> 1) and the tick
		// that finds OnTime <= 1 turns the light off, so the light is
		// still on one nanosecond before the third tick and off at it.
		time.Sleep(3*onOffTick - time.Nanosecond)
		synctest.Wait()
		if !light.isOn(t.Context()) {
			t.Fatal("the light turned off before the OnTime countdown elapsed")
		}
		if v, _ := srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); v != uint16(1) {
			t.Fatalf("OnTime one nanosecond before the last tick = %v, want 1", v)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if light.isOn(t.Context()) {
			t.Fatal("the light is still on after OnWithTimedOff(OnTime=3 tenths) elapsed")
		}
		if v, _ := srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); v != uint16(0) {
			t.Errorf("OnTime after the countdown = %v, want 0", v)
		}
		// Every tick reports what it changed — the request that started the
		// countdown is long answered, so nothing else would.
		reportedMu.Lock()
		defer reportedMu.Unlock()
		want := [][]datatype.AttributeID{{onoffdef.AttrOnOff, onoffdef.AttrOnTime}, {onoffdef.AttrOnTime}, {onoffdef.AttrOnTime}, {onoffdef.AttrOnOff, onoffdef.AttrOnTime}}
		if !reflect.DeepEqual(reported, want) {
			t.Errorf("reported changes = %v, want %v (the command, two countdown ticks, then the timed-off)", reported, want)
		}
	})
}

// TestDelayedOffReportsItsCountdown: the delayed-off guard's ticks report
// OffWaitTime as it runs down.
func TestDelayedOffReportsItsCountdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, srv := testLight(t, "guard")
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		if _, err := srv.Underlying().MatterInvoke(ctx, onoffdef.CmdOn, nil); err != nil {
			t.Fatalf("On: %v", err)
		}
		if _, err := srv.Underlying().MatterWrite(ctx, onoffdef.AttrOffWaitTime, uint16(2)); err != nil {
			t.Fatalf("write OffWaitTime: %v", err)
		}
		var reportedMu sync.Mutex
		var reported [][]datatype.AttributeID
		srv.OnChanged(func(ctx context.Context, _ onoffdef.State, change contract.Change) {
			ids := change.Attributes
			reportedMu.Lock()
			reported = append(reported, ids)
			reportedMu.Unlock()
		})
		if _, err := srv.Underlying().MatterInvoke(ctx, onoffdef.CmdOff, nil); err != nil {
			t.Fatalf("Off: %v", err)
		}
		time.Sleep(2 * onOffTick)
		synctest.Wait()
		if v, _ := srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOffWaitTime); v != uint16(0) {
			t.Fatalf("OffWaitTime after the guard = %v, want 0", v)
		}
		reportedMu.Lock()
		defer reportedMu.Unlock()
		want := [][]datatype.AttributeID{{onoffdef.AttrOnOff}, {onoffdef.AttrOffWaitTime}, {onoffdef.AttrOffWaitTime}}
		if !reflect.DeepEqual(reported, want) {
			t.Errorf("reported changes = %v, want %v (the command, then the two guard ticks)", reported, want)
		}
	})
}

// TestCeilingLightOnDoesNotDeadlockItsNotifier: switching the ceiling
// light fires the dimmer's change notification, whose subscriber — the
// bridge's changed-path check — reads the OnOff server back. That read
// must not wait on the command still running: the command, which waits for
// the notifier, would never return.
func TestCeilingLightOnDoesNotDeadlockItsNotifier(t *testing.T) {
	t.Parallel()
	light := newDemoCeilingLight("ceiling")
	dev, err := light.device(t.Context(), bridged(at16, "ceiling", "ceiling"))
	if err != nil {
		t.Fatal(err)
	}
	srv := dev.Server(onoffdef.ClusterID)
	reads := 0
	light.OnMatterValueChanged(func(context.Context) {
		if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); ok {
			reads++
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.CmdOn, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("On: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("On did not return: the change notification's read-back deadlocked on the command")
	}
	if !light.isOn() || reads != 1 {
		t.Fatalf("after On: on=%v, notifier read-backs=%d; want on and one read-back", light.isOn(), reads)
	}
}

// TestLightKeepsItsOnOffStateAcrossDispatches: the bridge asks a source for
// its cluster servers on every dispatch, so the light hands out the same
// OnOff server each time — a written OnTime reads back (TC-OO-2.1).
func TestLightKeepsItsOnOffStateAcrossDispatches(t *testing.T) {
	t.Parallel()
	light := newDemoLight("kept")
	dev, err := light.device(t.Context(), bridged(at16, "kept", "kept"))
	if err != nil {
		t.Fatal(err)
	}
	first := dev.Spec().Source.MatterClusterServers()[0]
	if _, err := first.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime, uint16(30)); err != nil {
		t.Fatalf("write OnTime: %v", err)
	}
	again := dev.Spec().Source.MatterClusterServers()[0]
	if v, _ := again.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnTime); v != uint16(30) {
		t.Fatalf("OnTime on the next dispatch = %v, want 30", v)
	}
}

// TestValveTravelsThroughATarget: Open sets TargetState and reads
// Transitioning while the head travels; on arrival CurrentState is Open and
// TargetState null again (TC-VALCC-3.1).
func TestValveTravelsThroughATarget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		v := newDemoValve("travel", 600)
		var notified atomic.Int32
		v.OnMatterValueChanged(func(context.Context) { notified.Add(1) })
		if err := v.Open(context.Background(), valveconfigurationandcontrol.OpenRequest{}); err != nil {
			t.Fatalf("Open: %v", err)
		}
		if st, _ := v.CurrentState(t.Context()); st != valveconfigurationandcontrol.ValveStateTransitioning {
			t.Fatalf("CurrentState right after Open = %v, want Transitioning", st)
		}
		if tg, ok := v.TargetState(t.Context()); !ok || tg != valveconfigurationandcontrol.ValveStateOpen {
			t.Fatalf("TargetState right after Open = %v/%v, want Open", tg, ok)
		}
		if d, ok := v.OpenDuration(t.Context()); !ok || d != 600 {
			t.Fatalf("OpenDuration while travelling open = %v/%v, want 600", d, ok)
		}
		if _, ok := v.RemainingDuration(t.Context()); !ok {
			t.Fatal("RemainingDuration while travelling open is null")
		}
		time.Sleep(valveTravel)
		synctest.Wait()
		if st, _ := v.CurrentState(t.Context()); st != valveconfigurationandcontrol.ValveStateOpen {
			t.Fatalf("CurrentState after travel = %v, want Open", st)
		}
		if _, ok := v.TargetState(t.Context()); ok {
			t.Fatal("TargetState after travel is still set, want null")
		}
		if n := notified.Load(); n != 2 {
			t.Fatalf("notifications = %d, want 2 (start, arrival)", n)
		}
		_ = v.Close(context.Background())
		time.Sleep(valveTravel)
		synctest.Wait()
		// Closing a closed valve moves nothing.
		before := notified.Load()
		_ = v.Close(context.Background())
		if st, _ := v.CurrentState(t.Context()); st != valveconfigurationandcontrol.ValveStateClosed {
			t.Fatalf("CurrentState after closing a closed valve = %v, want Closed", st)
		}
		if _, ok := v.TargetState(t.Context()); ok {
			t.Fatal("closing a closed valve set a TargetState")
		}
		time.Sleep(valveTravel)
		synctest.Wait()
		if n := notified.Load() - before; n != 1 {
			t.Fatalf("closing a closed valve notified %d times, want 1 (the command)", n)
		}
	})
}

// TestFridgeHasItsCoolingCabinetPart: the Refrigerator's mandatory
// TemperatureControlledCabinet is a part of the fridge's endpoint, states
// the Cooler condition the Refrigerator requires of a descendant, and
// serves TemperatureControl (TN + STEP) and the cabinet's
// RefrigeratorAndTemperatureControlledCabinetMode; the device-type
// validator reports nothing for either endpoint.
func TestFridgeHasItsCoolingCabinetPart(t *testing.T) {
	for id, want := range map[uint16]string{deviceTypeRefrigerator: "Refrigerator", deviceTypeTemperatureControlledCabinet: "TemperatureControlledCabinet"} {
		if name, _ := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(id)); name != want {
			t.Errorf("device type 0x%04X is %q in the snapshot, want %q", id, name, want)
		}
	}
	_, br := startFleetBridge(t)
	topo := br.Topology()
	fridge := mountedEndpoint(t, br, "demo:fridge:1")
	if fridge.DeviceType != datatype.DeviceTypeID(deviceTypeRefrigerator) || len(fridge.PartIDs) != 1 {
		t.Fatalf("fridge %+v: want a Refrigerator with one part", fridge)
	}
	cabinet := topo.FindByID(fridge.PartIDs[0])
	if cabinet == nil || cabinet.DeviceType != datatype.DeviceTypeID(deviceTypeTemperatureControlledCabinet) ||
		!slices.Equal(cabinet.DeviceConditions, []string{conditionCooler}) {
		t.Fatalf("the fridge's part is %+v, want a Cooler TemperatureControlledCabinet", cabinet)
	}
	for _, v := range endpoint.ValidateDeviceTypes(topo) {
		if v.Endpoint == fridge.ID || v.Endpoint == cabinet.ID {
			t.Errorf("device type violation: %s", v)
		}
	}
	if fm := readMounted(t, cabinet, tcdef.ClusterID, spec.AttrFeatureMap); fm != uint32(tcdef.FeatureTemperatureNumber|tcdef.FeatureTemperatureStep) {
		t.Errorf("cabinet TemperatureControl FeatureMap = %v, want TN | STEP", fm)
	}
	readMounted(t, cabinet, refrigeratorandtemperaturecontrolledcabinetmode.ClusterID, rvcrunmode.AttrCurrentMode)
	readMounted(t, fridge, refrigeratorandtemperaturecontrolledcabinetmode.ClusterID, rvcrunmode.AttrCurrentMode)

	// SetTemperature through the mounted server moves the setpoint.
	for _, srv := range endpoint.ClusterServers(cabinet) {
		if srv.MatterDescribe().ID != tcdef.ClusterID {
			continue
		}
		target := cabinetSetpoint + cabinetStep
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tcdef.CmdSetTemperature, tcdef.SetTemperatureRequest{TargetTemperature: &target}); err != nil {
			t.Fatalf("SetTemperature: %v", err)
		}
	}
	if v := readMounted(t, cabinet, tcdef.ClusterID, tcdef.AttrTemperatureSetpoint); v != cabinetSetpoint+cabinetStep {
		t.Errorf("TemperatureSetpoint after SetTemperature = %v", v)
	}
}

// TestWaterHeaterAndThermostatEnergyPreference: the electricity meter
// advertises ElectricalUtilityMeter (0x0511) and serves
// MeterIdentification; the water heater
// advertises WaterHeater (0x050F) and mounts what the device type
// mandates — WaterHeaterManagement, WaterHeaterMode, Thermostat with HEAT
// (parity/schema.json, the device type's effective requirements) — the
// thermostat serves EnergyPreference with BALA, and the device-type
// validator reports nothing for any of the three. They are held alone:
// the root's system clusters are the bridge's, not the assembled
// topology's, so the whole topology is not what this test judges.
func TestWaterHeaterAndThermostatEnergyPreference(t *testing.T) {
	if name, _ := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(deviceTypeWaterHeater)); name != "WaterHeater" {
		t.Errorf("device type 0x%04X is %q in the snapshot", deviceTypeWaterHeater, name)
	}
	_, br := startFleetBridge(t)
	heater := mountedEndpoint(t, br, "demo:waterheater:1")
	thermostat := mountedEndpoint(t, br, "demo:thermostat:1")
	meter := mountedEndpoint(t, br, "demo:meter:1")
	endpointtest.AssertDeviceTypeConformance(t, &endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{heater, thermostat, meter}})
	if v := readMounted(t, meter, mtriddef.ClusterID, mtriddef.AttrMeterSerialNumber); v != "DEMO-0001" {
		t.Errorf("meter serial number %v", v)
	}
	if v := readMounted(t, meter, mtriddef.ClusterID, mtriddef.AttrPointOfDelivery); v != nil {
		t.Errorf("meter point of delivery %v, want null", v)
	}

	if heater.DeviceType != datatype.DeviceTypeID(deviceTypeWaterHeater) {
		t.Fatalf("water heater advertises 0x%04X", heater.DeviceType)
	}
	if fm := readMounted(t, heater, whmdef.ClusterID, spec.AttrFeatureMap); fm != uint32(whmdef.FeatureEnergyManagement|whmdef.FeatureTankPercent) {
		t.Errorf("WaterHeaterManagement FeatureMap = %v, want EM | TP", fm)
	}
	if fm := readMounted(t, heater, thermostatdef.ClusterID, spec.AttrFeatureMap); fm != uint32(thermostatdef.FeatureHeating) {
		t.Errorf("water heater Thermostat FeatureMap = %v, want HEAT", fm)
	}
	readMounted(t, heater, waterheatermode.ClusterID, rvcrunmode.AttrCurrentMode)

	if fm := readMounted(t, thermostat, eprefdef.ClusterID, spec.AttrFeatureMap); fm != uint32(eprefdef.FeatureEnergyBalance) {
		t.Errorf("thermostat EnergyPreference FeatureMap = %v, want BALA", fm)
	}
	if v := readMounted(t, thermostat, eprefdef.ClusterID, eprefdef.AttrCurrentEnergyBalance); v != uint8(1) {
		t.Errorf("CurrentEnergyBalance = %v", v)
	}
}
