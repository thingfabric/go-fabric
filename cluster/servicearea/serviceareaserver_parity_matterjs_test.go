// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/service-area/ServiceAreaServerTest.ts
// at 2fc8945be: a robotic vacuum cleaner whose ServiceArea starts with or
// without EstimatedEndTime, without the Maps feature, and with supported
// areas that pass or break #assertSupportedAreas.
//
// matter.js adds RoboticVacuumCleanerDevice.with(ServiceAreaServer.with(…))
// to a MockServerNode; the port builds the Go device of that type with the
// servicearea server (device.HostServer) and starts it as a fabrictest
// device under the Aggregator. matter.js's node.add rejecting with
// "Behaviors have errors" is servicearea.New returning ErrInvalidState:
// the Go server checks its initial state when it is built, before a node
// serves it. Two Go forms differ from the matter.js options, the rules the
// cases test unchanged:
//
//   - "estimatedEndTime: undefined" and the default state are one Go
//     configuration: EstimatedEndTime not served (Config.EstimatedEndTime
//     false);
//   - the Go server requires a Selector (servicearea.ErrNoSelector) where
//     matter.js's selectAreas has a default; the port passes one that
//     accepts every selection, and no case selects.
//
// The RvcRunMode and RvcOperationalState options of createNode
// (ServiceAreaServerTest.ts:27-50) are the device type's other mandatory
// servers; the port declares them with the same values.
package servicearea_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	rvcrundef "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	sadef "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	devicelayer "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// Common Area Namespace tags (packages/node/src/tags/CommonAreaNamespaceTag.ts
// at 2fc8945be: Bathroom :31, Bedroom :33, Kitchen :112, LivingRoom :122).
const (
	tagBathroom   uint8 = 0x06
	tagBedroom    uint8 = 0x07
	tagKitchen    uint8 = 0x2F
	tagLivingRoom uint8 = 0x34
)

// mapsAndSelectWhileRunning is ServiceAreaServerTest.ts:16 DeviceType's
// ServiceAreaServer.with("Maps", "SelectWhileRunning").
const mapsAndSelectWhileRunning = sadef.FeatureMaps | sadef.FeatureSelectWhileRunning

// createNode is ServiceAreaServerTest.ts:20-55: a node serving a robotic
// vacuum cleaner with the ServiceArea of cfg.
func createNode(t *testing.T, cfg servicearea.Config) error {
	t.Helper()
	cfg.Selector = &device{}
	srv, err := servicearea.New(cfg)
	if err != nil {
		return err
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	rvc, err := devicelayer.NewRoboticVacuumCleaner(context.Background(), devicelayer.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("rvc:1"), Name: "rvc"},
		sadef.Declare{HostServer: srv},
		// createNode's run mode and operational state
		// (ServiceAreaServerTest.ts:27-49 at 2fc8945be), which device.New
		// requires.
		rvcrundef.Declare{Initial: rvcrundef.Patch{SupportedModes: &[]rvcrundef.ModeOptionStruct{
			{Label: "Idle", Mode: 0, ModeTags: []rvcrundef.ModeTagStruct{{Value: rvcrundef.ModeTagIdle}}},
			{Label: "Cleaning", Mode: 1, ModeTags: []rvcrundef.ModeTagStruct{{Value: rvcrundef.ModeTagCleaning}}},
		}, CurrentMode: new(uint8(0))}},
		rvcopdef.Declare{Initial: rvcopdef.Patch{
			OperationalStateList: &[]rvcopdef.OperationalStateStruct{{OperationalStateId: rvcopdef.OperationalStateError}},
			OperationalState:     new(rvcopdef.OperationalStateError),
		}})
	if err != nil {
		t.Fatal(err)
	}
	d := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{rvc}})
	if _, ok := d.EndpointOf("rvc:1"); !ok {
		t.Fatal("the vacuum cleaner has no endpoint")
	}
	return nil
}

// locatedArea is one supportedAreas entry of ServiceAreaServerTest.ts:111-160
// and :180-229: a location on a map, without a landmark.
func locatedArea(id, mapID uint32, name string, floor int16, areaType uint8) sadef.AreaStruct {
	return sadef.AreaStruct{
		AreaId: id,
		MapId:  spec.ValueOf(mapID),
		AreaInfo: sadef.AreaInfoStruct{
			LocationInfo: spec.ValueOf(sadef.Locationdesc{
				LocationName: name, FloorNumber: spec.ValueOf(floor), AreaType: spec.ValueOf(areaType),
			}),
			LandmarkInfo: spec.NullOf[sadef.LandmarkInfoStruct](),
		},
	}
}

// twoFloors is the supportedMaps of both supportedAreas cases.
var twoFloors = []sadef.MapStruct{{MapId: 1, Name: "Ground floor"}, {MapId: 2, Name: "First floor"}}

func TestParityMatterJS_ServiceAreaServerTest(t *testing.T) {
	t.Run("allows undefined estimatedEndTime", func(t *testing.T) {
		if err := createNode(t, servicearea.Config{Version: versiontest.Profile(), Features: mapsAndSelectWhileRunning}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("allows empty estimatedEndTime", func(t *testing.T) {
		if err := createNode(t, servicearea.Config{Version: versiontest.Profile(), Features: mapsAndSelectWhileRunning}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("initializes without the Maps feature", func(t *testing.T) {
		// RoboticVacuumCleanerDevice.with(ServiceAreaServer): no feature.
		if err := createNode(t, servicearea.Config{Version: versiontest.Profile()}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("correctly validate supportedAreas", func(t *testing.T) {
		// matter.js's case puts area 2 on map 3, which supportedMaps does
		// not list, and accepts it: #assertSupportedAreas does not check
		// map membership (ServiceAreaServer.ts:94-147). This module
		// follows connectedhomeip there and refuses it: a MapID outside
		// SupportedMaps is refused (Application Cluster §1.17.5.4.2;
		// ServiceAreaCluster.cpp:506-512 at 043d5633; a divergence): the case
		// runs with area 2 on map 1, and the map-3 form is refused.
		areas := func(kitchenMap uint32) []sadef.AreaStruct {
			return []sadef.AreaStruct{
				locatedArea(1, 1, "Living", 0, tagLivingRoom),
				locatedArea(2, kitchenMap, "Kitchen", 0, tagKitchen),
				locatedArea(3, 2, "Bedroom", 1, tagBedroom),
				locatedArea(4, 2, "Bathroom", 1, tagBathroom),
			}
		}
		if err := createNode(t, servicearea.Config{Version: versiontest.Profile(), Features: mapsAndSelectWhileRunning, SupportedMaps: twoFloors, SupportedAreas: areas(1)}); err != nil {
			t.Fatal(err)
		}
		err := createNode(t, servicearea.Config{Version: versiontest.Profile(), Features: mapsAndSelectWhileRunning, SupportedMaps: twoFloors, SupportedAreas: areas(3)})
		if !errors.Is(err, servicearea.ErrInvalidState) {
			t.Fatalf("an area on a map supportedMaps does not list: %v, want ErrInvalidState", err)
		}
	})

	t.Run("rejects with invalid supportedAreas", func(t *testing.T) {
		// Areas 3 and 4 share map 2 and an equal AreaInfo. (matter.js's
		// case has area 2 on map 3; on map 1 here, so the refusal is the
		// equal AreaInfo's, not the map membership.)
		err := createNode(t, servicearea.Config{
			Version:       versiontest.Profile(),
			Features:      mapsAndSelectWhileRunning,
			SupportedMaps: twoFloors,
			SupportedAreas: []sadef.AreaStruct{
				locatedArea(1, 1, "Living", 0, tagLivingRoom),
				locatedArea(2, 1, "Kitchen", 0, tagKitchen),
				locatedArea(3, 2, "Bedroom", 1, tagBedroom),
				locatedArea(4, 2, "Bedroom", 1, tagBedroom),
			},
		})
		if !errors.Is(err, servicearea.ErrInvalidState) || !strings.Contains(err.Error(), "same AreaInfo") {
			t.Fatalf("createNode: %v, want ErrInvalidState for the equal AreaInfo", err)
		}
	})
}
