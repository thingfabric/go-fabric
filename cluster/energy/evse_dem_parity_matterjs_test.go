// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_DeviceEnergyManagementServer builds every feature
// selection the definition allows and holds each against the matter.js
// conformance (spectest.CheckServer): FeatureMap, ClusterRevision, the
// attribute, command and event lists, the privileges and the read-only
// writes. A selection the definition refuses is refused by the server.
func TestParityMatterJS_DeviceEnergyManagementServer(t *testing.T) {
	t.Parallel()
	built := 0
	for features := range dem.Feature(1 << 7) {
		srv, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{Version: versiontest.Profile(), Features: features, Manager: energy.NopDemManager{}})
		if ferr := spec.CheckFeatures(dem.Definition(versiontest.Profile()), uint32(features)); ferr != nil {
			if err == nil {
				t.Errorf("selection 0x%02X built, the definition refuses it: %v", features, ferr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("selection 0x%02X: %v", features, err)
		}
		spectest.CheckServer(t, srv, dem.Definition(versiontest.Profile()), uint32(features))
		built++
	}
	if built == 0 {
		t.Fatal("no selection built")
	}
}

// TestParityMatterJS_EnergyEvseServer does the same for EnergyEvse, with
// and without the optional attributes and StartDiagnostics.
func TestParityMatterJS_EnergyEvseServer(t *testing.T) {
	t.Parallel()
	for features := range evse.Feature(1 << 5) {
		for _, optional := range []bool{false, true} {
			srv, err := energy.NewEnergyEvse(energy.EvseConfig{
				Version:  versiontest.Profile(),
				Features: features, UserMaximumChargeCurrent: optional, RandomizationDelayWindow: optional,
				ApproximateEvEfficiency: optional && features&evse.FeatureChargingPreferences != 0, StartDiagnostics: optional,
			})
			if ferr := spec.CheckFeatures(evse.Definition(versiontest.Profile()), uint32(features)); ferr != nil {
				if err == nil {
					t.Errorf("selection 0x%02X built, the definition refuses it: %v", features, ferr)
				}
				continue
			}
			if err != nil {
				t.Fatalf("selection 0x%02X: %v", features, err)
			}
			spectest.CheckServer(t, srv, evse.Definition(versiontest.Profile()), uint32(features))
		}
	}
}

// TestParityMatterJS_EvseDemSnapshot pins the snapshot facts the servers
// rest on: revisions, the commands' responses, the events' priorities,
// the enum values chip's rules name, and the device types: EnergyEvse
// 0x050C mandates EnergyEvse and EnergyEvseMode, DeviceEnergyManagement
// 0x050D mandates DeviceEnergyManagement.
func TestParityMatterJS_EvseDemSnapshot(t *testing.T) {
	t.Parallel()
	d := paritytest.ClusterSnapshot(t, dem.ClusterID)
	if d.Revision != dem.Definition(versiontest.Profile()).Revision {
		t.Errorf("DeviceEnergyManagement revision %d, generated %d", d.Revision, dem.Definition(versiontest.Profile()).Revision)
	}
	for name, conf := range map[string]string{
		"PowerAdjustRequest": "PA", "CancelPowerAdjustRequest": "PA", "StartTimeAdjustRequest": "STA",
		"PauseRequest": "PAU", "ResumeRequest": "PAU", "ModifyForecastRequest": "FA",
		"RequestConstraintBasedForecast": "CON", "CancelRequest": "STA | FA | CON",
	} {
		if c := d.Command(t, name); c.Response != "status" || c.Conformance != conf {
			t.Errorf("%s %+v, want status / %s", name, c, conf)
		}
	}
	for _, name := range []string{"PowerAdjustStart", "PowerAdjustEnd", "Paused", "Resumed"} {
		if e := d.Event(t, name); e.Priority != "info" {
			t.Errorf("%s %+v", name, e)
		}
	}
	e := paritytest.ClusterSnapshot(t, evse.ClusterID)
	if e.Revision != evse.Definition(versiontest.Profile()).Revision {
		t.Errorf("EnergyEvse revision %d, generated %d", e.Revision, evse.Definition(versiontest.Profile()).Revision)
	}
	if c := e.Command(t, "GetTargets"); c.Response != "GetTargetsResponse" {
		t.Errorf("GetTargets %+v", c)
	}
	if ev := e.Event(t, "Fault"); ev.Priority != "critical" {
		t.Errorf("Fault %+v", ev)
	}
	if a := e.Attribute(t, "UserMaximumChargeCurrent"); a.Access != "RW VM" || a.Conformance != "O" {
		t.Errorf("UserMaximumChargeCurrent %+v", a)
	}
	// The enum values chip's state machine names.
	for name, v := range map[string]uint8{
		"NotPluggedIn": uint8(evse.StateNotPluggedIn), "PluggedInDemand": uint8(evse.StatePluggedInDemand),
		"PluggedInCharging": uint8(evse.StatePluggedInCharging), "Fault": uint8(evse.StateFault),
	} {
		if !enumHas(evse.StateEnumDef(versiontest.Profile()), name, uint64(v)) {
			t.Errorf("StateEnum %s is not %d", name, v)
		}
	}
	for name, v := range map[string]uint8{
		"Disabled": uint8(evse.SupplyStateDisabled), "ChargingEnabled": uint8(evse.SupplyStateChargingEnabled),
		"DisabledError": uint8(evse.SupplyStateDisabledError), "DisabledDiagnostics": uint8(evse.SupplyStateDisabledDiagnostics),
		"Enabled": uint8(evse.SupplyStateEnabled),
	} {
		if !enumHas(evse.SupplyStateEnumDef(versiontest.Profile()), name, uint64(v)) {
			t.Errorf("SupplyStateEnum %s is not %d", name, v)
		}
	}
	for name, v := range map[string]uint8{
		"NoOptOut": uint8(dem.OptOutStateNoOptOut), "LocalOptOut": uint8(dem.OptOutStateLocalOptOut),
		"GridOptOut": uint8(dem.OptOutStateGridOptOut), "OptOut": uint8(dem.OptOutStateOptOut),
	} {
		if !enumHas(dem.OptOutStateEnumDef(versiontest.Profile()), name, uint64(v)) {
			t.Errorf("OptOutStateEnum %s is not %d", name, v)
		}
	}
	for _, c := range []struct {
		deviceType datatype.DeviceTypeID
		cluster    datatype.ClusterID
	}{
		{0x050C, evse.ClusterID},
		{0x050C, 0x009D}, // EnergyEvseMode
		{0x050D, dem.ClusterID},
	} {
		if !schema.DeviceTypeRequiresServerCluster(c.deviceType, c.cluster) {
			t.Errorf("device type 0x%04X does not require 0x%04X", c.deviceType, c.cluster)
		}
	}
}

func enumHas(e *spec.Enum, name string, v uint64) bool {
	for i := range e.Values {
		if e.Values[i].Name == name {
			return e.Values[i].Value == v
		}
	}
	return false
}
