// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package pump_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// The PumpConfigurationAndControl entry of parity/schema.json, the
// matter.js HEAD pin.
type snapCluster = *paritytest.Cluster

func pumpSnapshot(t *testing.T) snapCluster {
	t.Helper()
	return paritytest.ClusterSnapshot(t, pumpdef.ClusterID)
}

// conformance is the shared matter.js conformance evaluator.
var conformance = paritytest.Conformance

var featureByName = map[string]pumpdef.Feature{
	"PRSCONST": pumpdef.FeatureConstantPressure, "PRSCOMP": pumpdef.FeatureCompensatedPressure,
	"FLW": pumpdef.FeatureConstantFlow, "SPD": pumpdef.FeatureConstantSpeed, "TEMP": pumpdef.FeatureConstantTemperature,
	"AUTO": pumpdef.FeatureAutomatic, "LOCAL": pumpdef.FeatureLocalOperation,
}

func TestParityMatterJS_PumpRevisionIDsAndAccess(t *testing.T) {
	t.Parallel()
	js := pumpSnapshot(t)
	if pumpdef.Definition(versiontest.Profile()).Revision != js.Revision {
		t.Errorf("Revision = %d, want %d", pumpdef.Definition(versiontest.Profile()).Revision, js.Revision)
	}
	attrs := map[string]uint32{
		"MaxPressure": uint32(pumpdef.AttrMaxPressure), "MaxSpeed": uint32(pumpdef.AttrMaxSpeed), "MaxFlow": uint32(pumpdef.AttrMaxFlow),
		"MinConstPressure": uint32(pumpdef.AttrMinConstPressure), "MaxConstPressure": uint32(pumpdef.AttrMaxConstPressure),
		"MinCompPressure": uint32(pumpdef.AttrMinCompPressure), "MaxCompPressure": uint32(pumpdef.AttrMaxCompPressure),
		"MinConstSpeed": uint32(pumpdef.AttrMinConstSpeed), "MaxConstSpeed": uint32(pumpdef.AttrMaxConstSpeed),
		"MinConstFlow": uint32(pumpdef.AttrMinConstFlow), "MaxConstFlow": uint32(pumpdef.AttrMaxConstFlow),
		"MinConstTemp": uint32(pumpdef.AttrMinConstTemp), "MaxConstTemp": uint32(pumpdef.AttrMaxConstTemp),
		"PumpStatus": uint32(pumpdef.AttrPumpStatus), "EffectiveOperationMode": uint32(pumpdef.AttrEffectiveOperationMode),
		"EffectiveControlMode": uint32(pumpdef.AttrEffectiveControlMode), "Capacity": uint32(pumpdef.AttrCapacity), "Speed": uint32(pumpdef.AttrSpeed),
		"LifetimeRunningHours": uint32(pumpdef.AttrLifetimeRunningHours), "Power": uint32(pumpdef.AttrPower),
		"LifetimeEnergyConsumed": uint32(pumpdef.AttrLifetimeEnergyConsumed), "OperationMode": uint32(pumpdef.AttrOperationMode),
		"ControlMode": uint32(pumpdef.AttrControlMode),
	}
	writable := []datatype.AttributeID{pumpdef.AttrLifetimeRunningHours, pumpdef.AttrLifetimeEnergyConsumed, pumpdef.AttrOperationMode, pumpdef.AttrControlMode}
	srv := newFull(t, &device{})
	for _, a := range js.Attributes {
		if a.ID >= 0xFFF0 || a.Name == "AlarmMask" {
			continue // globals; AlarmMask is deprecated and not served
		}
		if id, ok := attrs[a.Name]; !ok || id != a.ID {
			t.Errorf("attribute %s (0x%04X) has constant 0x%04X (known %v)", a.Name, a.ID, id, ok)
		}
		if strings.HasPrefix(a.Access, "RW") != slices.Contains(writable, datatype.AttributeID(a.ID)) {
			t.Errorf("%s access %q disagrees with the server's writable set", a.Name, a.Access)
		}
		if strings.HasPrefix(a.Access, "RW") && (!strings.Contains(a.Access, "VM") || max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[datatype.AttributeID(a.ID)]) != 4) {
			t.Errorf("%s access %q: the server asks for Manage", a.Name, a.Access)
		}
	}
	if len(js.Commands) != 0 {
		t.Errorf("matter.js has %d commands; the server serves none", len(js.Commands))
	}
	for _, f := range js.Features {
		if want, ok := featureByName[f.Name]; !ok || uint32(want) != 1<<f.Bit {
			t.Errorf("feature %+v has no matching constant", f)
		}
	}
}

// TestParityMatterJS_PumpWireTypes checks every served attribute reads as
// the Go type the value writer encodes at the width matter.js declares.
func TestParityMatterJS_PumpWireTypes(t *testing.T) {
	t.Parallel()
	js := pumpSnapshot(t)
	d := &device{}
	d.st.Capacity, d.st.Speed, d.st.LifetimeRunningHours, d.st.Power, d.st.LifetimeEnergyConsumed = i16(1), u16(1), u32(1), u32(1), u32(1)
	srv, err := pump.New(pump.Config{
		Version: versiontest.Profile(),
		Source:  d, Features: pumpdef.FeatureConstantFlow | pumpdef.FeatureAutomatic, Attributes: append(slices.Clone(everyOptional), automaticLimits...),
		Limits: pump.Limits{
			MaxPressure: i16(1), MaxSpeed: u16(1), MaxFlow: u16(1), MinConstPressure: i16(1), MaxConstPressure: i16(1),
			MinCompPressure: i16(1), MaxCompPressure: i16(1), MinConstSpeed: u16(1), MaxConstSpeed: u16(1),
			MinConstFlow: u16(1), MaxConstFlow: u16(1), MinConstTemp: i16(1), MaxConstTemp: i16(1),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	goType := map[string]string{
		"int16": "int16", "uint16": "uint16", "uint24": "uint32", "uint32": "uint32",
		"OperationModeEnum": "uint8", "ControlModeEnum": "uint8", "PumpStatusBitmap": "uint16",
	}
	for _, a := range js.Attributes {
		if !slices.Contains(srv.MatterDescribe().Attributes, datatype.AttributeID(a.ID)) {
			continue
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(a.ID))
		if !ok {
			t.Errorf("%s not readable", a.Name)
			continue
		}
		if got := fmt.Sprintf("%T", v); got != goType[a.Type] {
			t.Errorf("%s (%s) reads as %s, want %s", a.Name, a.Type, got, goType[a.Type])
		}
	}
}

// TestParityMatterJS_PumpConformance builds feature combinations and
// checks the attribute list against each element's conformance,
// including the "<feature>, [AUTO]" limit pairs.
func TestParityMatterJS_PumpConformance(t *testing.T) {
	t.Parallel()
	js := pumpSnapshot(t)
	built := 0
	for f := range pumpdef.Feature(1 << 7) {
		for _, opt := range [][]datatype.AttributeID{nil, everyOptional, append(slices.Clone(everyOptional), automaticLimits...)} {
			srv, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: &device{}, Features: f, Attributes: opt})
			if err != nil {
				continue
			}
			built++
			names := map[string]bool{}
			for n, bit := range featureByName {
				names[n] = f&bit != 0
			}
			for _, a := range js.Attributes {
				if a.ID >= 0xFFF0 {
					continue
				}
				required, allowed := conformance(t, a.Conformance, names)
				has := slices.Contains(srv.MatterDescribe().Attributes, datatype.AttributeID(a.ID))
				if required && !has {
					t.Errorf("features 0x%02X opt 0x%X: mandatory %s (%q) missing", f, opt, a.Name, a.Conformance)
				}
				if has && !allowed {
					t.Errorf("features 0x%02X opt 0x%X: %s (%q) served but not allowed", f, opt, a.Name, a.Conformance)
				}
			}
			if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(f) {
				t.Errorf("FeatureMap = %v, want 0x%02X", fm, f)
			}
		}
	}
	if built == 0 {
		t.Fatal("no configuration built")
	}
	// "O.a+": no control feature at all is refused.
	if _, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: &device{}, Features: pumpdef.FeatureAutomatic | pumpdef.FeatureLocalOperation}); err == nil {
		t.Error("a pump without any control feature was accepted")
	}
}

// TestParityMatterJS_PumpEventsAndPriorities declares every event and
// checks EventList and each emitted priority against matter.js.
func TestParityMatterJS_PumpEventsAndPriorities(t *testing.T) {
	t.Parallel()
	js := pumpSnapshot(t)
	all := make([]datatype.EventID, 0, len(js.Events))
	want := map[uint32]contract.EventPriority{}
	for _, e := range js.Events {
		if e.Conformance != "O" {
			t.Errorf("event %s conformance %q; the server treats every event as optional", e.Name, e.Conformance)
		}
		all = append(all, datatype.EventID(e.ID))
		want[e.ID] = contract.EventPriorityInfo
		if e.Priority == "critical" {
			want[e.ID] = contract.EventPriorityCritical
		}
	}
	srv, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: &device{}, Features: pumpdef.FeatureConstantSpeed, Events: all})
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.MatterDescribe().Events; !slices.Equal(got, all) {
		t.Errorf("EventList = %v, want %v", got, all)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(0)
	for _, id := range all {
		if err := srv.EmitEvent(context.Background(), id, nil); err != nil {
			t.Fatalf("EmitEvent(0x%02X): %v", id, err)
		}
	}
	for _, e := range rec.events {
		if e.priority != want[uint32(e.event)] {
			t.Errorf("event 0x%02X priority %d, want %d", e.event, e.priority, want[uint32(e.event)])
		}
	}
}

// TestParityMatterJS_PumpDeviceType pins Pump (0x0303): it mandates this
// cluster and OnOff.
func TestParityMatterJS_PumpDeviceType(t *testing.T) {
	t.Parallel()
	if name, _ := schema.DeviceTypeName(pump.DeviceTypePump); name != "Pump" {
		t.Errorf("device type 0x%04X is %q", pump.DeviceTypePump, name)
	}
	for _, c := range []uint32{uint32(pumpdef.ClusterID), 0x0006} {
		if !schema.DeviceTypeRequiresServerCluster(pump.DeviceTypePump, datatype.ClusterID(c)) {
			t.Errorf("Pump does not mandate 0x%04X in the snapshot", c)
		}
	}
}

// TestParityMatterJS_PumpEnumValues pins the enum and bitmap values
// against pump-configuration-and-control.element.ts:130-159.
func TestParityMatterJS_PumpEnumValues(t *testing.T) {
	t.Parallel()
	got := []uint16{
		uint16(pumpdef.OperationModeNormal), uint16(pumpdef.OperationModeMinimum), uint16(pumpdef.OperationModeMaximum), uint16(pumpdef.OperationModeLocal),
		uint16(pumpdef.ControlModeConstantSpeed), uint16(pumpdef.ControlModeConstantPressure), uint16(pumpdef.ControlModeProportionalPressure),
		uint16(pumpdef.ControlModeConstantFlow), uint16(pumpdef.ControlModeConstantTemperature), uint16(pumpdef.ControlModeAutomatic),
		uint16(pumpdef.PumpStatusDeviceFault), uint16(pumpdef.PumpStatusSupplyFault), uint16(pumpdef.PumpStatusSpeedLow), uint16(pumpdef.PumpStatusSpeedHigh),
		uint16(pumpdef.PumpStatusLocalOverride), uint16(pumpdef.PumpStatusRunning), uint16(pumpdef.PumpStatusRemotePressure),
		uint16(pumpdef.PumpStatusRemoteFlow), uint16(pumpdef.PumpStatusRemoteTemperature),
	}
	want := []uint16{0, 1, 2, 3, 0, 1, 2, 3, 5, 7, 1, 2, 4, 8, 16, 32, 64, 128, 256}
	if !slices.Equal(got, want) {
		t.Errorf("enum values %v, want %v", got, want)
	}
}
