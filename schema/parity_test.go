// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema_test

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestDeviceTypeRevisionLookup verifies the DeviceTypeRevision helper returns
// the expected revisions for the root, the Aggregator and a set of bridged types.
// Mirrors the cases in cluster/core/parity_matterjs_test.go
// TestParityMatterJS_DeviceTypeRevisions.
func TestDeviceTypeRevisionLookup(t *testing.T) {
	t.Parallel()

	cases := []struct {
		id      uint32
		name    string
		wantRev uint16
	}{
		{0x0016, "RootNode", 5},
		{0x000E, "Aggregator", 2},
		{0x0013, "BridgedNode", 3},
		{0x0015, "ContactSensor", 2},
		{0x0043, "WaterLeakDetector", 2},
		{0x002C, "AirQualitySensor", 1},
		{0x0076, "SmokeCoAlarm", 2},
		{0x0106, "LightSensor", 4},
		{0x0107, "OccupancySensor", 4},
		{0x0302, "TemperatureSensor", 3},
		{0x0305, "PressureSensor", 3},
		{0x0307, "HumiditySensor", 3},
		{0x000F, "GenericSwitch", 3},
		{0x0100, "OnOffLight", 4},
		{0x0101, "DimmableLight", 4},
		{0x010A, "OnOffPlugInUnit", 5},
		{0x010C, "ColorTemperatureLight", 5},
		{0x010D, "ExtendedColorLight", 5},
		{0x0202, "WindowCovering", 7},
		{0x0301, "Thermostat", 7},
		{0x000A, "DoorLock", 4},
	}

	for _, c := range cases {
		rev, ok := versiontest.Profile().DeviceTypeRevision(datatype.DeviceTypeID(c.id))
		if !ok {
			t.Errorf("device type 0x%04X (%s) not found in generated schema", c.id, c.name)
			continue
		}
		if rev != c.wantRev {
			t.Errorf("device type 0x%04X (%s): schema revision %d != expected %d",
				c.id, c.name, rev, c.wantRev)
		}
	}
}

// TestSchemaCompleteness verifies that the generated maps hold at least
// minClusters clusters and minDeviceTypes device types, each with a revision.
// A sudden drop here means the snapshot was truncated or the generator broke.
func TestSchemaCompleteness(t *testing.T) {
	t.Parallel()

	const (
		minClusters    = 100 // matter.js at 2fc8945be has 135; allow some slack for future removals
		minDeviceTypes = 60  // matter.js at 2fc8945be has 91
	)

	clusters := 0
	for id := range versiontest.Profile().Clusters() {
		clusters++
		if _, ok := versiontest.Profile().ClusterRevision(id); !ok {
			t.Errorf("cluster 0x%04X has a name but no revision", id)
		}
	}
	if clusters < minClusters {
		t.Errorf("the snapshot has %d clusters, want at least %d — regenerate schema", clusters, minClusters)
	}
	deviceTypes := 0
	for id := range versiontest.Profile().DeviceTypes() {
		deviceTypes++
		if _, ok := versiontest.Profile().DeviceTypeRevision(id); !ok {
			t.Errorf("device type 0x%04X has a name but no revision", id)
		}
	}
	if deviceTypes < minDeviceTypes {
		t.Errorf("the snapshot has %d device types, want at least %d — regenerate schema", deviceTypes, minDeviceTypes)
	}
}
