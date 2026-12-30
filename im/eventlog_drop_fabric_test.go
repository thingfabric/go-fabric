// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestEventLogDropFabric: the fabric-sensitive records of the removed
// fabric leave the log; another fabric's, and a record of an event that is
// not fabric-sensitive whatever its payload, stay.
func TestEventLogDropFabric(t *testing.T) {
	t.Parallel()
	of := func(cluster datatype.ClusterID, event datatype.EventID, fabric datatype.FabricIndex) EventRecord {
		return EventRecord{Cluster: cluster, EventID: event, Fabric: fabric, HasFabric: true}
	}
	l := NewEventLog(versiontest.Profile())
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

// appended is the record as l stamped it; the test's own log refuses none.
func appended(l *EventLog, rec EventRecord) EventRecord {
	stamped, ok := l.AppendRecord(rec)
	if !ok {
		panic("the event log refused a record")
	}
	return stamped
}

// TestEventLogRefusesTheEventsOfAGoneFabric: a fabric-sensitive record of a
// dropped fabric is not taken and uses no number, until the index is
// admitted; a record of another event is taken whatever fabric it names, and
// so is one of an index nobody dropped.
func TestEventLogRefusesTheEventsOfAGoneFabric(t *testing.T) {
	t.Parallel()
	l := NewEventLog(versiontest.Profile())
	var ceilings []datatype.EventNumber
	l.SetCeilingPersistence(func(ceiling datatype.EventNumber) error {
		ceilings = append(ceilings, ceiling)
		return nil
	}, 1)
	sensitive := func(f datatype.FabricIndex) EventRecord {
		return EventRecord{Cluster: 0x001F, EventID: 0, Fabric: f, HasFabric: true}
	}
	first := appended(l, sensitive(1)).Number
	l.DropFabric(1)
	stored := len(ceilings)
	if rec, ok := l.AppendRecord(sensitive(1)); ok || rec.Number != 0 {
		t.Fatalf("a record of the gone fabric was taken: %+v", rec)
	}
	if len(ceilings) != stored {
		t.Error("the refused record moved the stored ceiling")
	}
	leave := appended(l, EventRecord{Cluster: 0x0028, EventID: 2, Fabric: 1, HasFabric: true})
	if leave.Number != first+1 {
		t.Errorf("the next record has number %d, want %d", leave.Number, first+1)
	}
	appended(l, sensitive(2))
	appended(l, EventRecord{Cluster: 0x001F, EventID: 0})
	l.AdmitFabric(1)
	if got := appended(l, sensitive(1)); got.Number != first+4 {
		t.Errorf("after the admission number %d, want %d", got.Number, first+4)
	}
}

// TestEventLogDropFabricAgainstAppenders: whatever appends while the fabric
// is dropped, no fabric-sensitive record of it is in the log afterwards.
func TestEventLogDropFabricAgainstAppenders(t *testing.T) {
	t.Parallel()
	l := NewEventLog(versiontest.Profile())
	l.SetCeilingPersistence(func(datatype.EventNumber) error { return nil }, 1)
	var appenders sync.WaitGroup
	for range 8 {
		appenders.Go(func() {
			for range 100 {
				l.AppendRecord(EventRecord{Cluster: 0x001F, EventID: 0, Fabric: 1, HasFabric: true})
			}
		})
	}
	l.DropFabric(1)
	appenders.Wait()
	if got := l.Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0); len(got) != 0 {
		t.Errorf("%d records of the dropped fabric", len(got))
	}
}
