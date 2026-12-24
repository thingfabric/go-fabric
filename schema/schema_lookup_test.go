// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestClusterName_KnownCluster verifies that ClusterName returns the
// canonical matter.js name for a known cluster ID.
//
// Mirrors matter.js packages/model/src/standard/elements/on-off.element.ts:19
// (cluster id 0x0006 → name "OnOff").
func TestClusterName_KnownCluster(t *testing.T) {
	t.Parallel()
	name, ok := ClusterName(0x0006)
	if !ok {
		t.Fatal("ClusterName(0x0006) returned ok=false, want true")
	}
	if name != "OnOff" {
		t.Errorf("ClusterName(0x0006) = %q, want %q", name, "OnOff")
	}
}

// TestClusterName_UnknownCluster verifies that ClusterName returns
// ("", false) for an ID not in the snapshot.
func TestClusterName_UnknownCluster(t *testing.T) {
	t.Parallel()
	name, ok := ClusterName(0xFFFF_FFFF)
	if ok {
		t.Fatalf("ClusterName(0xFFFFFFFF) returned ok=true (name=%q), want false", name)
	}
	if name != "" {
		t.Errorf("ClusterName(unknown) = %q, want empty string", name)
	}
}

// TestClusterRevision_KnownClusters: for four well-known clusters
// ClusterRevision answers the entry of the generated table (clusters.go).
// The wanted value is read from that table, so no revision number is pinned
// here.
func TestClusterRevision_KnownClusters(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id   uint32
		want uint16
	}{
		{0x0006, clusterRevisions[0x0006]}, // OnOff — whatever the snapshot says
		{0x0028, clusterRevisions[0x0028]}, // BasicInformation
		{0x001D, clusterRevisions[0x001D]}, // Descriptor
		{0x003E, clusterRevisions[0x003E]}, // OperationalCredentials
	}
	for _, tc := range cases {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			rev, ok := ClusterRevision(datatype.ClusterID(tc.id))
			if !ok {
				t.Fatalf("ClusterRevision(0x%04X) ok=false", tc.id)
			}
			if rev != tc.want {
				t.Errorf("ClusterRevision(0x%04X) = %d, want %d", tc.id, rev, tc.want)
			}
			if rev == 0 {
				t.Errorf("ClusterRevision(0x%04X) is 0, snapshot data looks corrupt", tc.id)
			}
		})
	}
}

// TestDeviceTypeName_KnownDeviceType verifies that DeviceTypeName returns
// the canonical matter.js name for a known device type.
//
// Mirrors matter.js packages/node/src/devices/on-off-light.ts
// (device type 0x0100 → name "OnOffLight").
func TestDeviceTypeName_KnownDeviceType(t *testing.T) {
	t.Parallel()
	name, ok := DeviceTypeName(0x0100)
	if !ok {
		t.Fatal("DeviceTypeName(0x0100) returned ok=false, want true")
	}
	if name != "OnOffLight" {
		t.Errorf("DeviceTypeName(0x0100) = %q, want %q", name, "OnOffLight")
	}
}

// TestDeviceTypeName_UnknownDeviceType verifies ("", false) for unknown IDs.
func TestDeviceTypeName_UnknownDeviceType(t *testing.T) {
	t.Parallel()
	name, ok := DeviceTypeName(0xFFFF)
	if ok {
		t.Fatalf("DeviceTypeName(unknown) returned ok=true (name=%q), want false", name)
	}
	if name != "" {
		t.Errorf("DeviceTypeName(unknown) = %q, want empty string", name)
	}
}

// TestDeviceTypeRevision_KnownDeviceTypes: three well-known device types are
// known, with a revision other than 0; the number is not compared.
func TestDeviceTypeRevision_KnownDeviceTypes(t *testing.T) {
	t.Parallel()
	cases := []uint32{
		0x0100, // OnOffLight
		0x000E, // Aggregator
		0x0013, // BridgedNode
	}
	for _, id := range cases {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			rev, ok := DeviceTypeRevision(datatype.DeviceTypeID(id))
			if !ok {
				t.Fatalf("DeviceTypeRevision(0x%04X) ok=false", id)
			}
			if rev == 0 {
				t.Errorf("DeviceTypeRevision(0x%04X) is 0, snapshot data looks corrupt", id)
			}
		})
	}
}

// TestDeviceTypeRevision_Unknown verifies (0, false) for unknown device type.
func TestDeviceTypeRevision_Unknown(t *testing.T) {
	t.Parallel()
	rev, ok := DeviceTypeRevision(0xFFFF)
	if ok {
		t.Fatalf("DeviceTypeRevision(unknown) returned ok=true (rev=%d)", rev)
	}
	if rev != 0 {
		t.Errorf("DeviceTypeRevision(unknown) = %d, want 0", rev)
	}
}

// TestClusterRevision_Unknown verifies (0, false) for an unknown cluster.
func TestClusterRevision_Unknown(t *testing.T) {
	t.Parallel()
	rev, ok := ClusterRevision(0xFFFF_FFFF)
	if ok {
		t.Fatalf("ClusterRevision(unknown) returned ok=true (rev=%d)", rev)
	}
	if rev != 0 {
		t.Errorf("ClusterRevision(unknown) = %d, want 0", rev)
	}
}

func TestDeviceTypeRequiresServerCluster(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dt      datatype.DeviceTypeID
		cluster datatype.ClusterID
		want    bool
	}{
		{0x0100, 0x0004, true},  // OnOffLight requires Groups (on-off-light.element.ts: M)
		{0x010A, 0x0004, true},  // OnOffPlugInUnit requires Groups
		{0x0202, 0x0004, false}, // WindowCovering: Groups is "Active, O"
		{0x0301, 0x0004, false}, // Thermostat: Groups is "Active"
		{0x0302, 0x0004, false}, // TemperatureSensor has no Groups
		{0xFFFF, 0x0004, false}, // unknown device type
	}
	for _, c := range cases {
		if got := DeviceTypeRequiresServerCluster(c.dt, c.cluster); got != c.want {
			t.Errorf("DeviceTypeRequiresServerCluster(0x%04X, 0x%04X) = %v, want %v", c.dt, c.cluster, got, c.want)
		}
	}
}

// TestSnapshotAccessorsReturnCopies: the tables are unexported, and a slice
// an accessor returns is the caller's: changing it changes no table.
func TestSnapshotAccessorsReturnCopies(t *testing.T) {
	t.Parallel()
	const onOffLight datatype.DeviceTypeID = 0x0100
	for name, get := range map[string]func(datatype.DeviceTypeID) ([]datatype.ClusterID, bool){
		"DeviceTypeServerClusters":          DeviceTypeServerClusters,
		"DeviceTypeMandatoryServerClusters": DeviceTypeMandatoryServerClusters,
	} {
		ids, ok := get(onOffLight)
		if !ok || len(ids) == 0 {
			t.Fatalf("%s(OnOffLight) = %v, %v; want clusters", name, ids, ok)
		}
		first := ids[0]
		ids[0] = 0xFFFF
		if again, _ := get(onOffLight); again[0] != first {
			t.Errorf("%s: changing the returned slice changed the table (%#x, want %#x)", name, again[0], first)
		}
	}
	if ids, ok := DeviceTypeServerClusters(0xFFFF_FFFF); ok || ids != nil {
		t.Errorf("DeviceTypeServerClusters(unknown) = %v, %v; want nil, false", ids, ok)
	}
}

// TestSnapshotIteratorsAscendAndCover: Clusters and DeviceTypes yield every
// entry of their table once, in ascending id order, with its name.
func TestSnapshotIteratorsAscendAndCover(t *testing.T) {
	t.Parallel()
	var prevC datatype.ClusterID
	n := 0
	for id, name := range Clusters() {
		if n > 0 && id <= prevC {
			t.Fatalf("Clusters yields 0x%04X after 0x%04X", id, prevC)
		}
		if want := clusterNames[id]; name != want {
			t.Errorf("Clusters yields 0x%04X %q, want %q", id, name, want)
		}
		prevC, n = id, n+1
	}
	if n != len(clusterNames) {
		t.Errorf("Clusters yields %d clusters, the table holds %d", n, len(clusterNames))
	}
	var prevD datatype.DeviceTypeID
	n = 0
	for id, name := range DeviceTypes() {
		if n > 0 && id <= prevD {
			t.Fatalf("DeviceTypes yields 0x%04X after 0x%04X", id, prevD)
		}
		if want := deviceTypeNames[id]; name != want {
			t.Errorf("DeviceTypes yields 0x%04X %q, want %q", id, name, want)
		}
		prevD, n = id, n+1
	}
	if n != len(deviceTypeNames) {
		t.Errorf("DeviceTypes yields %d device types, the table holds %d", n, len(deviceTypeNames))
	}
	for range Clusters() {
		break // an early stop ends the iteration without a panic
	}
}
