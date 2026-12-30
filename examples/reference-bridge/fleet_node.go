// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	actionsdef "thingfabric.dev/go-fabric/cluster/spec/actions"
	ecodef "thingfabric.dev/go-fabric/cluster/spec/ecosysteminformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// The node-level clusters of the reference daemon: Actions on the
// Aggregator, PowerSourceConfiguration on the root, EcosystemInformation
// on one bridged endpoint. Their contents are this daemon's demo data; the
// endpoint ids they name are known only once the topology is assembled,
// so both lists are read through the live topology.

// The StableKeys the node clusters point at.
const (
	// evsePowerKey is the EV charger's PowerSource part (fleet_evse.go
	// parts), the node's one PowerSource endpoint that is a power source
	// of its own rather than a battery of a sensor.
	evsePowerKey = device.StringKey("demo:evse:power")
	// lampKey is the desk lamp, the endpoint the demo actions switch.
	lampKey = device.StringKey("demo:light:1")
)

// endpointByKey returns the live endpoint number of the bridged device or
// part with key; false before the first assembly or for a key the
// topology does not hold.
func endpointByKey(topology node.BridgeTopology, key device.StringKey) (datatype.EndpointNumber, bool) {
	return findByKey(topology.Devices, key)
}

func findByKey(devices []node.BridgedDevice, key device.StringKey) (datatype.EndpointNumber, bool) {
	for i := range devices {
		d := &devices[i]
		if d.Key == key {
			return d.Endpoint, true
		}
		if n, ok := findByKey(d.Parts, key); ok {
			return n, true
		}
	}
	return 0, false
}

// attachNodeProviders points PowerSourceConfiguration's Sources at the EV
// charger's PowerSource endpoint (and the root's battery under --camera-sim), the demo actions at the desk lamp's and
// the fleet's endpoint lookup at the live topology. Attached after Start,
// as the PartsList providers are.
func attachNodeProviders(topology func() node.BridgeTopology, pscfg *node.PowerSourceConfigurationServer, f *fleet) {
	resolve := func(key device.StringKey) (datatype.EndpointNumber, bool) { return endpointByKey(topology(), key) }
	f.endpointOf = resolve
	actions := f.actions
	if pscfg != nil {
		rootBattery := f.rootBattery
		pscfg.SetSourcesProvider(func(context.Context) []datatype.EndpointNumber {
			var sources []datatype.EndpointNumber
			if id, ok := resolve(evsePowerKey); ok {
				sources = append(sources, id)
			}
			if rootBattery {
				// --camera-sim's root battery (fleet_cert.go).
				sources = append(sources, 0)
			}
			return sources
		})
	}
	if actions != nil {
		actions.setLampEndpoint(func() (datatype.EndpointNumber, bool) { return resolve(lampKey) })
	}
}

// --- Actions on the Aggregator -------------------------------------------

// The demo's ids: one endpoint list, two actions. connectedhomeip's
// all-clusters app serves three actions that support no command at all
// (all-clusters-common/include/bridged-actions-stub.h:36-40 at 043d5633,
// ActionStructStorage(…, 0, kInactive)); these two support InstantAction, so a
// controller can run them.
const (
	demoLivingRoomList uint16 = 0x0010
	// demoLightsOn is the action the certification case runs
	// (TC-ACT-3.2.test.ts:15).
	demoLightsOn  uint16 = 0x1001
	demoLightsOff uint16 = 0x2001
)

// demoActions is the Aggregator's [node.ActionsHost]: two scenes
// over the living room, which holds the desk lamp. An instant action
// leaves its action Inactive, so it raises no StateChanged.
type demoActions struct {
	light *demoLight

	mu   sync.RWMutex
	lamp func() (datatype.EndpointNumber, bool)
}

var _ node.ActionsHost = (*demoActions)(nil)

func newDemoActions(light *demoLight) *demoActions { return &demoActions{light: light} }

func (a *demoActions) setLampEndpoint(fn func() (datatype.EndpointNumber, bool)) {
	a.mu.Lock()
	a.lamp = fn
	a.mu.Unlock()
}

// ActionList implements [node.ActionsHost].
func (*demoActions) ActionList(_ context.Context) []actionsdef.ActionStruct {
	return []actionsdef.ActionStruct{
		{
			ActionId: demoLightsOn, Name: "Lights On", Type: actionsdef.ActionTypeScene,
			EndpointListId: demoLivingRoomList, SupportedCommands: actionsdef.CommandBitsInstantAction,
			State: actionsdef.ActionStateInactive,
		},
		{
			ActionId: demoLightsOff, Name: "Lights Off", Type: actionsdef.ActionTypeScene,
			EndpointListId: demoLivingRoomList, SupportedCommands: actionsdef.CommandBitsInstantAction,
			State: actionsdef.ActionStateInactive,
		},
	}
}

// EndpointLists implements [node.ActionsHost]: the living room, with
// the desk lamp once the topology numbers it.
func (a *demoActions) EndpointLists(_ context.Context) []actionsdef.EndpointListStruct {
	endpoints := []datatype.EndpointNumber{}
	a.mu.RLock()
	lamp := a.lamp
	a.mu.RUnlock()
	if lamp != nil {
		if id, ok := lamp(); ok {
			endpoints = append(endpoints, id)
		}
	}
	return []actionsdef.EndpointListStruct{{
		EndpointListId: demoLivingRoomList, Name: "Living Room", Type: actionsdef.EndpointListTypeRoom, Endpoints: endpoints,
	}}
}

// HandleAction implements [node.ActionsHost]. The server has
// already refused an unknown action and a command the action does not
// support, so only InstantAction on one of the two reaches here.
func (a *demoActions) HandleAction(ctx context.Context, req node.ActionRequest) error {
	on := req.ActionID == demoLightsOn
	if a.light != nil {
		a.light.setOn(ctx, on)
	}
	slog.Info("actions.applied", slog.Int("action", int(req.ActionID)), slog.Bool("on", on))
	return nil
}

// --- EcosystemInformation on a bridged endpoint ------------------------------

// demoEcosystemFabric is the fabric the demo directory belongs to: the
// first fabric index a commissioner is given. A controller on another
// fabric reads the directory empty (filtered) or redacted (unfiltered).
const demoEcosystemFabric datatype.FabricIndex = 1

// demoEcosystemEdited is when the ecosystem's names and places were last
// edited, an epoch-us: 2026-01-01.
var demoEcosystemEdited = matterMicros(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

// demoEcosystem is a static [node.EcosystemDirectory]: the air
// quality sensor as the ecosystem behind the bridge knows it, in one room.
type demoEcosystem struct {
	version surface.Version
	name    string
}

var _ node.EcosystemDirectory = demoEcosystem{}

// EcosystemDevices implements [node.EcosystemDirectory].
func (e demoEcosystem) EcosystemDevices(context.Context) []ecodef.EcosystemDeviceStruct {
	name := e.name
	original := datatype.EndpointNumber(1)
	airQuality := contract.MeasurementClassDeviceType(contract.MeasurementCO2)
	return []ecodef.EcosystemDeviceStruct{{
		DeviceName:         &name,
		DeviceNameLastEdit: &demoEcosystemEdited,
		OriginalEndpoint:   &original,
		DeviceTypes: []ecodef.DeviceTypeStruct{{
			DeviceType: airQuality,
			Revision:   deviceTypeRevision(e.version, airQuality),
		}},
		UniqueLocationIds:         []string{"living-room"},
		UniqueLocationIdsLastEdit: demoEcosystemEdited,
		FabricIndex:               demoEcosystemFabric,
	}}
}

// EcosystemLocations implements [node.EcosystemDirectory].
func (demoEcosystem) EcosystemLocations(context.Context) []ecodef.EcosystemLocationStruct {
	return []ecodef.EcosystemLocationStruct{{
		UniqueLocationId: "living-room",
		LocationDescriptor: ecodef.Locationdesc{
			LocationName: "Living Room",
			FloorNumber:  spec.Nullable[int16]{Value: 0},
			AreaType:     spec.Nullable[uint8]{Null: true},
		},
		LocationDescriptorLastEdit: demoEcosystemEdited,
		FabricIndex:                demoEcosystemFabric,
	}}
}
