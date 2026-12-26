// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/schema"
)

const (
	supplyID        = 0xFFF1_0020
	plantID         = 0xFFF1_0021
	optionalPlantID = 0xFFF1_0022
	lightPlantID    = 0xFFF1_0023
	hubID           = 0xFFF1_0024
	pairPlantID     = 0xFFF1_0025
)

// utilityComponentModel has the utility device type Supply. Plant must have two
// or more of it, PairPlant no more than two, and OptionalPlant and the node
// device type Hub may have one, always with LT on its OnOff; LightPlant needs a
// Light, which is no utility (utilityComponentFixtureModel,
// packages/model/test/logic/device-types/DeviceTypeConformanceTest.ts:570-606 at
// 2fc8945be).
func utilityComponentModel() *dtLookups {
	supply := func(c schema.Conformance, count schema.CountRange) []schema.DeviceTypeRequirement {
		return []schema.DeviceTypeRequirement{componentReq("Supply", supplyID, c, count, 0, clusterReq("OnOff", 6, confM(), featureReq("LT", 0, confM())))}
	}
	onOff := []schema.DeviceTypeRequirement{clusterReq("OnOff", 6, confM())}
	return syntheticModel(
		nil,
		&schema.DeviceTypeDefinition{ID: rootID, Name: "RootNode", Classification: "node"},
		&schema.DeviceTypeDefinition{ID: hubID, Name: "Hub", Classification: "node", Requirements: supply(confO(), schema.CountRange{})},
		&schema.DeviceTypeDefinition{ID: supplyID, Name: "Supply", Classification: "utility", Requirements: onOff},
		&schema.DeviceTypeDefinition{ID: lightID, Name: "Light", Classification: "simple", Requirements: onOff},
		&schema.DeviceTypeDefinition{ID: plantID, Name: "Plant", Classification: "simple", Requirements: supply(confM(), minCount(2))},
		&schema.DeviceTypeDefinition{ID: pairPlantID, Name: "PairPlant", Classification: "simple", Requirements: supply(confM(), maxCount(2))},
		&schema.DeviceTypeDefinition{ID: optionalPlantID, Name: "OptionalPlant", Classification: "simple", Requirements: supply(confO(), schema.CountRange{})},
		&schema.DeviceTypeDefinition{
			ID: lightPlantID, Name: "LightPlant", Classification: "simple",
			Requirements: []schema.DeviceTypeRequirement{componentReq("Light", lightID, confM(), schema.CountRange{}, 0)},
		},
	)
}

// TestDeviceTypeUtilityComponentParityMatterJS ports the four cases of
// "DeviceTypeConformance with a utility component on the composing endpoint"
// (packages/model/test/logic/device-types/DeviceTypeConformanceTest.ts:608-679
// at 2fc8945be).
func TestDeviceTypeUtilityComponentParityMatterJS(t *testing.T) {
	t.Parallel()
	details := func(t *testing.T, got []DeviceTypeViolation, want ...string) {
		t.Helper()
		if d := detailsOf(got); !slices.Equal(d, want) {
			t.Errorf("details %q, want %q", d, want)
		}
	}
	t.Run("counts the composing endpoint when its own device type list declares the utility component", func(t *testing.T) {
		t.Parallel()
		l, f := utilityComponentModel(), newFakeTree()
		root := f.add("root", nil, rootID)

		got := f.check(l, f.add("alone", root, plantID, supplyID).server(6, "LT"))
		wantKinds(t, got, "instanceCount device:Supply")
		details(t, got, "Endpoints with the component device type Supply: min 2 required, 1 present")

		split := f.add("split", root, plantID, supplyID).server(6, "LT")
		f.add("supply", split, supplyID).server(6, "LT")
		wantKinds(t, f.check(l, split))

		crowded := f.add("crowded", root, pairPlantID, supplyID).server(6, "LT")
		f.add("supply1", crowded, supplyID).server(6, "LT")
		f.add("supply2", crowded, supplyID).server(6, "LT")
		details(t, f.check(l, crowded), "Endpoints with the component device type Supply: max 2 required, 3 present")
	})
	t.Run("judges the composing endpoint by the nested requirements of a utility component it declares", func(t *testing.T) {
		t.Parallel()
		l, f := utilityComponentModel(), newFakeTree()
		root := f.add("root", nil, rootID)

		got := f.check(l, f.add("plant", root, optionalPlantID, supplyID).server(6))
		wantKinds(t, got, "missing device:OptionalPlant/Supply")
		details(t, got, "Endpoint is component Supply of OptionalPlant plant but fails OnOff.LT")

		wantKinds(t, f.check(l, f.add("lit", root, optionalPlantID, supplyID).server(6, "LT")))
	})
	t.Run("judges a node endpoint by the nested requirements of a utility component it declares", func(t *testing.T) {
		t.Parallel()
		l, f := utilityComponentModel(), newFakeTree()
		wantKinds(t, f.check(l, f.add("hub", nil, hubID, supplyID).server(6)), "missing device:Hub/Supply")
	})
	t.Run("does not count the composing endpoint for a component that is not a utility device type", func(t *testing.T) {
		t.Parallel()
		l, f := utilityComponentModel(), newFakeTree()
		plant := f.add("plant", f.add("root", nil, rootID), lightPlantID, lightID).server(6)
		details(t, f.check(l, plant), "Endpoints with the component device type Light: min 1 required, 0 present")
	})
}
