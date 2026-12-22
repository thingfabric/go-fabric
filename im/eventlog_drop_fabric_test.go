// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestEventLogDropFabric: the fabric-sensitive records of the removed
// fabric leave the log; another fabric's, and a record of an event that is
// not fabric-sensitive whatever its payload, stay.
func TestEventLogDropFabric(t *testing.T) {
	t.Parallel()
	of := func(cluster datatype.ClusterID, event datatype.EventID, fabric datatype.FabricIndex) EventRecord {
		return EventRecord{Cluster: cluster, EventID: event, Fabric: fabric, HasFabric: true}
	}
	l := NewEventLog()
	l.AppendRecord(of(0x001F, 0, 1))
	l.AppendRecord(of(0x001F, 0, 2))
	l.AppendRecord(of(0x0097, 0, 1))
	l.AppendRecord(of(0x0028, 2, 1)) // BasicInformation Leave
	if n := l.DropFabric(1); n != 2 {
		t.Fatalf("dropped %d, want 2", n)
	}
	got := l.Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0)
	if len(got) != 2 || got[0].Cluster != 0x001F || got[1].Cluster != 0x0028 {
		t.Fatalf("left %+v", got)
	}
	if n := l.DropFabric(9); n != 0 {
		t.Fatalf("dropped %d for an unknown fabric", n)
	}
}
