// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// The edges of the auxiliary ACL's synchronisation and read that no other
// test reaches.

// failingAuxSource is an auxSource whose AuxiliaryACL fails while failing
// is set.
type failingAuxSource struct {
	auxSource
	mu      sync.Mutex
	failing bool
}

func (s *failingAuxSource) AuxiliaryACL(ctx context.Context, fabric datatype.FabricIndex) ([]contract.ACLEntry, error) {
	s.mu.Lock()
	failing := s.failing
	s.mu.Unlock()
	if failing {
		return nil, errors.New("source down")
	}
	return s.auxSource.AuxiliaryACL(ctx, fabric)
}

func auxUpdates(e *gcRecordingEmitter) []acldef.AuxiliaryAccessUpdatedEvent {
	var out []acldef.AuxiliaryAccessUpdatedEvent
	for _, ev := range e.take() {
		if u, ok := ev.data.(acldef.AuxiliaryAccessUpdatedEvent); ok {
			out = append(out, u)
		}
	}
	return out
}

func newAuxACL(t *testing.T, src core.AuxiliaryACLSource) (*core.AccessControl, *gcRecordingEmitter) {
	t.Helper()
	acl, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	em := &gcRecordingEmitter{}
	acl.SetMatterEventEmitter(em)
	if src != nil {
		acl.RegisterAuxiliaryProvider(context.Background(), src)
	}
	return acl, em
}

// TestAuxiliaryBatchEndWithoutABeginOpensNothing: an end without a begin
// leaves the batch count at zero, so a later nested batch still syncs once,
// at its outer end.
func TestAuxiliaryBatchEndWithoutABeginOpensNothing(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1}}
	acl, em := newAuxACL(t, src)
	ctx := context.Background()
	acl.EndAuxiliaryBatch(ctx)
	acl.BeginAuxiliaryBatch()
	acl.BeginAuxiliaryBatch()
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	acl.EndAuxiliaryBatch(ctx)
	if got := auxUpdates(em); len(got) != 0 {
		t.Fatalf("events after the inner end of a nested batch: %+v, want none", got)
	}
	acl.EndAuxiliaryBatch(ctx)
	if got := auxUpdates(em); len(got) != 1 || got[0].FabricIndex != 1 {
		t.Fatalf("events after the outer end: %+v, want one for fabric 1", got)
	}
}

// TestAuxiliaryBatchWithoutASource: a batch on a server without an
// auxiliary source syncs nothing.
func TestAuxiliaryBatchWithoutASource(t *testing.T) {
	t.Parallel()
	acl, em := newAuxACL(t, nil)
	before := acl.MatterDataVersion()
	acl.BeginAuxiliaryBatch()
	acl.EndAuxiliaryBatch(context.Background())
	if acl.MatterDataVersion() != before || len(auxUpdates(em)) != 0 {
		t.Fatal("a batch without an auxiliary source changed the cluster")
	}
}

// TestAuxiliarySyncOnASourceErrorKeepsTheState: a source that fails keeps
// the entries applied before — no event, no DataVersion change — and the
// AuxiliaryAcl read fails rather than answering an empty list.
func TestAuxiliarySyncOnASourceErrorKeepsTheState(t *testing.T) {
	t.Parallel()
	src := &failingAuxSource{auxSource: auxSource{fabrics: []datatype.FabricIndex{1}}}
	acl, em := newAuxACL(t, src)
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	_ = auxUpdates(em)
	before := acl.MatterDataVersion()
	src.mu.Lock()
	src.failing = true
	src.mu.Unlock()
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	if acl.MatterDataVersion() != before {
		t.Error("a failing source moved the DataVersion")
	}
	if got := auxUpdates(em); len(got) != 0 {
		t.Errorf("a failing source emitted %+v", got)
	}
	if v, ok := acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007); ok {
		t.Errorf("AuxiliaryAcl with a failing source = %+v, want unreadable", v)
	}
}

// fabricsFailOnce is an auxSource whose Fabrics fails while failing is set.
type fabricsFailOnce struct {
	auxSource
	failing atomic.Bool
}

func (s *fabricsFailOnce) Fabrics(ctx context.Context) ([]datatype.FabricIndex, error) {
	if s.failing.Load() {
		return nil, errors.New("source down")
	}
	return s.auxSource.Fabrics(ctx)
}

// TestAuxiliaryEventSurvivesAFailedFabricsRead: when the source cannot list
// its fabrics, the change is owed whole, and AuxiliaryAccessUpdated comes
// with the next run instead of never.
func TestAuxiliaryEventSurvivesAFailedFabricsRead(t *testing.T) {
	t.Parallel()
	src := &fabricsFailOnce{auxSource: auxSource{fabrics: []datatype.FabricIndex{1}}}
	acl, em := newAuxACL(t, src)
	src.failing.Store(true)
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	if got := auxUpdates(em); len(got) != 0 {
		t.Fatalf("events while the source is down: %+v", got)
	}
	src.failing.Store(false)
	acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007) // a read settles what is owed
	if got := auxUpdates(em); len(got) != 1 || got[0].FabricIndex != 1 {
		t.Fatalf("events once the source answers: %+v, want one for fabric 1", got)
	}
}

// TestAuxiliarySyncWithoutAChange: a signal whose entries did not change
// keeps the DataVersion and emits nothing.
func TestAuxiliarySyncWithoutAChange(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1}}
	acl, em := newAuxACL(t, src)
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	_ = auxUpdates(em)
	before := acl.MatterDataVersion()
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
	if acl.MatterDataVersion() != before {
		t.Error("an unchanged signal moved the DataVersion")
	}
	if got := auxUpdates(em); len(got) != 0 {
		t.Errorf("an unchanged signal emitted %+v", got)
	}
}

// TestAuxiliaryEventOnlyForAKnownFabric: entries of a fabric the node does
// not hold change nothing anyone is told of.
func TestAuxiliaryEventOnlyForAKnownFabric(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1}}
	_, em := newAuxACL(t, src)
	src.emit(auxEntry(1, []datatype.EndpointNumber{1}), auxEntry(3, []datatype.EndpointNumber{1}))
	got := auxUpdates(em)
	if len(got) != 1 || got[0].FabricIndex != 1 {
		t.Fatalf("events %+v, want one for fabric 1", got)
	}
}

// TestAuxiliaryEventAdminNode: the event names the CASE subject of the
// change's request; a PASE request and a request without a subject name
// none.
func TestAuxiliaryEventAdminNode(t *testing.T) {
	t.Parallel()
	base := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want datatype.NodeID // 0: none
	}{
		{"CASE subject", contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.NodeID = 0xA1; s.CATs = nil; return s }()), 0xA1},
		{"PASE", contract.WithSubject(base, func() contract.Subject {
			s := contract.SubjectOf(base)
			s.AuthMode = datatype.AuthModePASE
			s.NodeID = 0xA1
			s.CATs = nil
			return s
		}()), 0},
		{"no subject", base, 0},
	} {
		src := &auxSource{fabrics: []datatype.FabricIndex{1}}
		acl, em := newAuxACL(t, src)
		acl.BeginAuxiliaryBatch()
		src.emit(auxEntry(1, []datatype.EndpointNumber{1}))
		acl.EndAuxiliaryBatch(tc.ctx)
		got := auxUpdates(em)
		if len(got) != 1 {
			t.Fatalf("%s: events %+v, want one", tc.name, got)
		}
		switch a := nodeOrNil(got[0].AdminNodeId); {
		case tc.want == 0 && a != nil:
			t.Errorf("%s: AdminNodeID %#x, want none", tc.name, *a)
		case tc.want != 0 && (a == nil || *a != tc.want):
			t.Errorf("%s: AdminNodeID %v, want %#x", tc.name, a, tc.want)
		}
	}
}

// TestAuxiliaryACLSplitEdges: a wildcard (empty) subject list stays one
// entry, and a subject list of exactly twice the limit splits into two.
func TestAuxiliaryACLSplitEdges(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1}}
	acl, _ := newAuxACL(t, src)
	wildcard := auxEntry(1, []datatype.EndpointNumber{1})
	wildcard.Subjects = nil
	src.emit(wildcard, auxEntry(1, []datatype.EndpointNumber{2}, 1, 2, 3, 4, 5, 6, 7, 8))
	v, ok := acl.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0007)
	if !ok {
		t.Fatal("AuxiliaryAcl unreadable")
	}
	got := v.([]acldef.AccessControlEntryStruct)
	if len(got) != 3 {
		t.Fatalf("AuxiliaryAcl = %d entries, want 3 (the wildcard one, then 4 + 4 subjects): %+v", len(got), got)
	}
	if len(got[0].Subjects.Value) != 0 || len(got[1].Subjects.Value) != 4 || len(got[2].Subjects.Value) != 4 {
		t.Fatalf("AuxiliaryAcl subjects %v %v %v, want [] and 4 + 4", got[0].Subjects.Value, got[1].Subjects.Value, got[2].Subjects.Value)
	}
}

// TestAuxiliaryEntriesGoWithTheirFabric: the source cannot be read while a
// fabric is removed, so no synchronisation reports its entries gone. The
// removal does; and the next fabric at the index is told of its own entries,
// the same ones included, and of nothing when it has none.
func TestAuxiliaryEntriesGoWithTheirFabric(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		entries []contract.ACLEntry
		updates int
	}{
		{"the same entries", []contract.ACLEntry{auxEntry(2, []datatype.EndpointNumber{3})}, 1},
		{"no entry", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			src := &failingAuxSource{auxSource: auxSource{fabrics: []datatype.FabricIndex{1, 2}}}
			acl, em := newAuxACL(t, src)
			fail := func(failing bool) {
				src.mu.Lock()
				src.failing = failing
				src.mu.Unlock()
			}
			src.emit(auxEntry(2, []datatype.EndpointNumber{3}))
			if got := auxUpdates(em); len(got) != 1 {
				t.Fatalf("precondition: %d updates, want 1", len(got))
			}
			fail(true)
			src.emit() // the fabric's groups go
			var moved []datatype.AttributeID
			acl.OnAttributeChange(func(_ context.Context, change contract.Change) { moved = append(moved, change.Attributes...) })
			before := acl.MatterDataVersion()
			if err := acl.MatterDropFabric(context.Background(), 2); err != nil {
				t.Fatal(err)
			}
			if acl.MatterDataVersion() == before || !slices.Equal(moved, []datatype.AttributeID{acldef.AttrAuxiliaryAcl}) {
				t.Errorf("the drop reported %v at data version %d (before %d), want AuxiliaryAcl and the next version", moved, acl.MatterDataVersion(), before)
			}
			fail(false)
			before = acl.MatterDataVersion()
			src.emit(c.entries...)
			if got := auxUpdates(em); len(got) != c.updates {
				t.Errorf("%d updates for the next fabric at the index, want %d: %+v", len(got), c.updates, got)
			}
			if bumped := acl.MatterDataVersion() != before; bumped != (c.updates > 0) {
				t.Errorf("the next fabric's synchronisation moved the data version: %t", bumped)
			}
		})
	}
}

// loggingEmitter records every event in an event log, as the bridge does, and
// runs told after each.
type loggingEmitter struct {
	log  *im.EventLog
	told func(event contract.FabricEvent)
}

func (e loggingEmitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, _ contract.EventPriority) {
	ev := data.(contract.FabricEvent)
	e.log.AppendRecord(im.EventRecord{Endpoint: endpoint, Cluster: cluster, EventID: event, Payload: data, Fabric: ev.EventFabric(), HasFabric: true})
	e.told(ev)
}

// TestAuxiliaryEventOfAFabricThatWentMeanwhile: one synchronisation tells the
// changes of two fabrics; the second fabric is removed while the first one's
// event is told, and the log has none of the second's.
func TestAuxiliaryEventOfAFabricThatWentMeanwhile(t *testing.T) {
	t.Parallel()
	src := &auxSource{fabrics: []datatype.FabricIndex{1, 2}}
	acl, _ := newAuxACL(t, src)
	log := im.NewEventLog(versiontest.Profile())
	told := map[datatype.FabricIndex]bool{}
	acl.SetMatterEventEmitter(loggingEmitter{log: log, told: func(ev contract.FabricEvent) {
		told[ev.EventFabric()] = true
		if ev.EventFabric() == 1 {
			if err := acl.MatterDropFabric(context.Background(), 2); err != nil {
				t.Error(err)
			}
			log.DropFabric(2)
		}
	}})
	src.emit(auxEntry(1, []datatype.EndpointNumber{3}), auxEntry(2, []datatype.EndpointNumber{3}))
	if !told[1] || !told[2] {
		t.Fatalf("the synchronisation told %v, want both fabrics", told)
	}
	for _, rec := range log.Query(0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0) {
		if rec.Fabric != 1 {
			t.Errorf("the log has an event of fabric %d", rec.Fabric)
		}
	}
}
