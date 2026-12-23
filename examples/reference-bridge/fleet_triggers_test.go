// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	"thingfabric.dev/go-fabric/endpoint"

	"thingfabric.dev/go-fabric/contract"

	booleanstateconfiguration "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"

	mtrid "thingfabric.dev/go-fabric/cluster/spec/meteridentification"
	"thingfabric.dev/go-fabric/datatype"
)

// TestBoolCfgTestEventTriggers: the contact sensor's
// BooleanStateConfiguration server carries out its own triggers (the
// module's boolcfg.Server, a contract.TestEventTriggerHandler the node
// collects): SensorTrigger raises the enabled alarms, SensorUntrigger
// clears them, the endpoint bits are ignored; the fleet's host handler no
// longer takes them.
func TestBoolCfgTestEventTriggers(t *testing.T) {
	f, b := startFleetBridge(t)
	ctx := context.Background()
	if err := f.testEventTrigger(ctx, boolcfg.TriggerSensorTrigger); !errors.Is(err, contract.ErrUnknownTestEventTrigger) {
		t.Fatalf("the fleet took SensorTrigger: %v", err)
	}
	// The node finds the server where its dispatcher looks: among the
	// topology's cluster servers, not behind a wrapper.
	var srv contract.TestEventTriggerHandler
	for _, ep := range b.Topology().Endpoints {
		for _, s := range endpoint.ClusterServers(ep) {
			if s == f.contact.config.Underlying() {
				srv, _ = s.(contract.TestEventTriggerHandler)
			}
		}
	}
	if srv == nil {
		t.Fatalf("the topology serves the contact sensor's %T as no test event trigger handler", f.contact.config.Underlying())
	}
	if err := srv.HandleTestEventTrigger(ctx, boolcfg.TriggerSensorTrigger|0x0000_0014_0000_0000); err != nil {
		t.Fatalf("SensorTrigger: %v", err)
	}
	if got := f.contact.config.Get(ctx).AlarmsActive; got != booleanstateconfiguration.AlarmModeVisual {
		t.Fatalf("AlarmsActive after SensorTrigger = %v, want visual", got)
	}
	if err := srv.HandleTestEventTrigger(ctx, boolcfg.TriggerSensorUntrigger); err != nil {
		t.Fatalf("SensorUntrigger: %v", err)
	}
	if got := f.contact.config.Get(ctx).AlarmsActive; got != 0 {
		t.Fatalf("AlarmsActive after SensorUntrigger = %v, want none", got)
	}
}

// TestMeterTestEventTriggers replays the energy-gateway app's handler
// (MeterIdentificationEventTriggers.cpp:184-238): two updates alternate
// the presets, the clear restores what the first update saved.
func TestMeterTestEventTriggers(t *testing.T) {
	f, _ := startFleetBridge(t)
	ctx := context.Background()
	read := func(id uint32) any {
		t.Helper()
		v, _ := f.meter.srv.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		return v
	}
	beforeType, beforeSerial := read(uint32(mtrid.AttrMeterType)), read(uint32(mtrid.AttrMeterSerialNumber))
	if beforeType != nil {
		t.Fatalf("MeterType before the test event = %v, want null", beforeType)
	}

	if err := f.testEventTrigger(ctx, triggerMeterAttributesValueUpdate); err != nil {
		t.Fatalf("AttributesValueUpdate: %v", err)
	}
	if got := read(uint32(mtrid.AttrMeterSerialNumber)); got != "TST-123456789" {
		t.Fatalf("MeterSerialNumber after the first update = %v", got)
	}
	if got := read(uint32(mtrid.AttrMeterType)); got != uint8(mtrid.MeterTypeUtility) {
		t.Fatalf("MeterType after the first update = %v (%T)", got, got)
	}
	if err := f.testEventTrigger(ctx, triggerMeterAttributesValueUpdate); err != nil {
		t.Fatalf("AttributesValueUpdate: %v", err)
	}
	if got := read(uint32(mtrid.AttrPointOfDelivery)); got != "New delivery point" {
		t.Fatalf("PointOfDelivery after the second update = %v", got)
	}

	if err := f.testEventTrigger(ctx, triggerMeterAttributesValueUpdateClear); err != nil {
		t.Fatalf("AttributesValueUpdateClear: %v", err)
	}
	if got := read(uint32(mtrid.AttrMeterType)); got != nil {
		t.Fatalf("MeterType after the clear = %v, want null", got)
	}
	if got := read(uint32(mtrid.AttrMeterSerialNumber)); got != beforeSerial {
		t.Fatalf("MeterSerialNumber after the clear = %v, want %v", got, beforeSerial)
	}
	if got := read(uint32(mtrid.AttrPointOfDelivery)); got != nil {
		t.Fatalf("PointOfDelivery after the clear = %v, want null", got)
	}
}
