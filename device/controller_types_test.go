// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// controllerParity is what one matter.js controller device file states
// (packages/node/src/devices/<name>.ts at 2fc8945be): the type's identity,
// its `server.mandatory` / `server.optional` blocks and its
// `client.mandatory` / `client.optional` blocks, transcribed in order: this
// file ports parts of matter.js packages/node/src/devices —
// packages/node/src/devices/on-off-light-switch.ts:75-95 is the shape of all eleven.
// CastingVideoClient (packages/node/src/devices/casting-video-client.ts:182-212 at 2fc8945be: the Binding
// server, the optional ContentAppObserver server, client behaviours only)
// has the same shape and is held here too.
type controllerParity struct {
	ty                              *Type
	id                              datatype.DeviceTypeID
	revision                        uint16
	serverMandatory, serverOptional []string
	clientMandatory, clientOptional []string
}

var controllerTypes = []controllerParity{
	{
		OnOffLightSwitchType(versiontest.Profile()), 0x0103, 4,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"Identify", "OnOff"},
		[]string{"Groups", "ScenesManagement"},
	},
	{
		DimmerSwitchType(versiontest.Profile()), 0x0104, 4,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"Identify", "OnOff", "LevelControl"},
		[]string{"Groups", "ScenesManagement"},
	},
	{
		ColorDimmerSwitchType(versiontest.Profile()), 0x0105, 4,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"Identify", "OnOff", "LevelControl", "ColorControl"},
		[]string{"Groups", "ScenesManagement"},
	},
	{
		ControlBridgeType(versiontest.Profile()), 0x0840, 4,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"Identify", "Groups", "OnOff", "LevelControl", "ScenesManagement", "ColorControl"},
		[]string{"IlluminanceMeasurement", "OccupancySensing"},
	},
	{
		OnOffSensorType(versiontest.Profile()), 0x0850, 4,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"Identify", "OnOff"},
		[]string{"Groups", "LevelControl", "ScenesManagement", "ColorControl"},
	},
	{
		DoorLockControllerType(versiontest.Profile()), 0x000B, 4,
		[]string{"Binding"},
		nil,
		[]string{"DoorLock"},
		[]string{"Groups", "ScenesManagement"},
	},
	{
		WindowCoveringControllerType(versiontest.Profile()), 0x0203, 5,
		[]string{"Binding"},
		[]string{"Identify"},
		[]string{"WindowCovering"},
		[]string{"Identify", "Groups"},
	},
	{
		ThermostatControllerType(versiontest.Profile()), 0x030A, 2,
		[]string{"Binding"},
		nil,
		[]string{"Thermostat"},
		[]string{"Identify", "Groups", "ScenesManagement"},
	},
	{
		PumpControllerType(versiontest.Profile()), 0x0304, 5,
		[]string{"Identify", "Binding"},
		nil,
		[]string{"OnOff", "PumpConfigurationAndControl"},
		[]string{"Identify", "Groups", "LevelControl", "ScenesManagement", "TemperatureMeasurement", "PressureMeasurement", "FlowMeasurement"},
	},
	{
		ClosureControllerType(versiontest.Profile()), 0x023E, 2,
		[]string{"Binding"},
		nil,
		[]string{"ClosureControl"},
		[]string{"Identify", "ClosureDimension"},
	},
	{
		VideoRemoteControlType(versiontest.Profile()), 0x002A, 2,
		[]string{"Binding"},
		nil,
		[]string{"OnOff", "MediaPlayback", "KeypadInput"},
		[]string{"LevelControl", "WakeOnLan", "Channel", "TargetNavigator", "MediaInput", "LowPower", "ContentLauncher", "AudioOutput", "ApplicationLauncher", "AccountLogin", "ContentControl"},
	},
	{
		CastingVideoClientType(versiontest.Profile()), 0x0029, 2,
		[]string{"Binding"},
		[]string{"ContentAppObserver"},
		[]string{"OnOff", "KeypadInput", "ContentLauncher", "ApplicationBasic"},
		[]string{"LevelControl", "Messages", "WakeOnLan", "Channel", "TargetNavigator", "MediaPlayback", "MediaInput", "LowPower", "AudioOutput", "ApplicationLauncher", "AccountLogin", "ContentControl"},
	},
}

func splitNames(reqs []ClusterRequirement) (mandatory, optional []string) {
	for _, r := range reqs {
		if r.Mandatory {
			mandatory = append(mandatory, r.Name)
		} else {
			optional = append(optional, r.Name)
		}
	}
	return mandatory, optional
}

// TestControllerDeviceTypesParity: each of the eleven controller device
// types and CastingVideoClient names its identity, its servers and its
// client set as the matter.js device file does, and its client set is the snapshot's clientCluster
// requirements (parity/schema.json, read through schema), mandatory where
// the conformance is "M" — what matter.js's RequirementGenerator emits as
// `client.mandatory`.
func TestControllerDeviceTypesParity(t *testing.T) {
	t.Parallel()
	for _, c := range controllerTypes {
		ty := c.ty
		t.Run(ty.Name, func(t *testing.T) {
			t.Parallel()
			if ty.ID != c.id || ty.Revision != c.revision {
				t.Errorf("identity 0x%04X r%d, want 0x%04X r%d", ty.ID, ty.Revision, c.id, c.revision)
			}
			if got, ok := Lookup(versiontest.Profile(), c.id); !ok || got.ID != ty.ID || got.Name != ty.Name {
				t.Error("not in the registry")
			}
			sm, so := splitNames(ty.Servers)
			if !slices.Equal(sm, c.serverMandatory) || !slices.Equal(so, c.serverOptional) {
				t.Errorf("servers %v / %v, want %v / %v", sm, so, c.serverMandatory, c.serverOptional)
			}
			cm, co := splitNames(ty.Clients)
			if !slices.Equal(cm, c.clientMandatory) || !slices.Equal(co, c.clientOptional) {
				t.Errorf("clients %v / %v, want %v / %v", cm, co, c.clientMandatory, c.clientOptional)
			}
			def, ok := versiontest.Profile().DeviceTypeDefinitionOf(c.id)
			if !ok {
				t.Fatal("not in the snapshot")
			}
			snapshot := map[uint32]bool{}
			for i := range def.Requirements {
				r := &def.Requirements[i]
				if r.Element != schema.RequirementClientCluster || r.Conformance.Text == "X" {
					continue
				}
				snapshot[r.Referent.ID] = r.Conformance.Text == "M"
			}
			if len(snapshot) != len(ty.Clients) {
				t.Errorf("%d client requirements, the snapshot states %d", len(ty.Clients), len(snapshot))
			}
			for _, r := range ty.Clients {
				m, ok := snapshot[uint32(r.ID)]
				if !ok || m != r.Mandatory {
					t.Errorf("client %s (0x%04X): mandatory %v, the snapshot %v (stated %v)", r.Name, r.ID, r.Mandatory, m, ok)
				}
				if r.Definition != nil {
					t.Errorf("client %s carries a server definition", r.Name)
				}
			}
			// Binding is Base's "Simple & Client": every controller type
			// mandates a bindable application client.
			if b, ok := ty.Server(0x001E); !ok || !b.Mandatory || !b.BaseMandated {
				t.Errorf("Binding %+v", b)
			}
		})
	}
}

// TestControllerDeviceDeclaresClients: a constructed OnOffLightSwitch
// declares the type's mandatory clients and those WithClientClusters adds
// (matter.js MutableEndpoint.ts:53-61, :123-129), each once, and mounts
// the module's Binding server.
func TestControllerDeviceDeclaresClients(t *testing.T) {
	t.Parallel()
	d, err := NewOnOffLightSwitch(context.Background(), testOptions("switch"), WithClientClusters(0x0004, 0x0006))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Spec().ClientClusters; !slices.Equal(got, []datatype.ClusterID{0x0003, 0x0006, 0x0004}) {
		t.Fatalf("ClientClusters %v", got)
	}
	if d.Binding() == nil {
		t.Fatal("no Binding server")
	}
	plain, err := NewOnOffLightSwitch(context.Background(), Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: testOptions("plain").StableKey})
	if err != nil {
		t.Fatal(err)
	}
	if got := plain.Spec().ClientClusters; !slices.Equal(got, []datatype.ClusterID{0x0003, 0x0006}) {
		t.Fatalf("ClientClusters %v", got)
	}
}
