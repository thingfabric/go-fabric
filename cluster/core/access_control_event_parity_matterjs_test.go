// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// fabricACLStore is an ACL store that keeps every fabric's list apart, as
// the module's store does (store/acl.go ListACL by fabric index).
type fabricACLStore struct {
	noACLExtensions
	mu    sync.Mutex
	lists map[datatype.FabricIndex][]mstore.ACLEntry
}

func (s *fabricACLStore) ListACL(_ context.Context, fabric datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mstore.ACLEntry(nil), s.lists[fabric]...), nil
}

func (s *fabricACLStore) ReplaceACL(_ context.Context, fabric datatype.FabricIndex, entries []mstore.ACLEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists[fabric] = append([]mstore.ACLEntry(nil), entries...)
	return nil
}

func (s *fabricACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mstore.FabricRecord, 0, len(s.lists))
	for _, fabric := range slices.Sorted(maps.Keys(s.lists)) {
		out = append(out, mstore.FabricRecord{FabricIndex: fabric})
	}
	return out, nil
}

// TestParityMatterJS_AccessControlEventTest ports matter.js
// packages/node/test/behaviors/access-control/AccessControlEventTest.ts,
// it "reports the removed entry of the writing fabric when other fabrics'
// entries come first": the ACL holds two Operate entries of another fabric
// ahead of the writing fabric's admin entry and a second entry of its own;
// the writing fabric writes its list back as the admin entry alone, and the
// one Removed event carries the removed entry and the writing fabric.
func TestParityMatterJS_AccessControlEventTest(t *testing.T) {
	t.Parallel()
	t.Run("reports the removed entry of the writing fabric when other fabrics' entries come first", func(t *testing.T) {
		t.Parallel()
		const own, other datatype.FabricIndex = 1, 2
		operate := func(fabric datatype.FabricIndex, subject uint64) mstore.ACLEntry {
			return mstore.ACLEntry{FabricIndex: fabric, Privilege: datatype.Privilege(3) /* Operate */, AuthMode: datatype.AuthMode(2) /* CASE */, Subjects: []uint64{subject}}
		}
		admin := minimalACLEntry(own)
		admin.Subjects = []uint64{112233}
		store := &fabricACLStore{lists: map[datatype.FabricIndex][]mstore.ACLEntry{
			other: {operate(other, 0x20), operate(other, 0x21)},
			own:   {admin, operate(own, 0x10)},
		}}
		ac := newAccessControlWithStore(t, store)
		ac.SetEndpoint(0)
		emitter := &fakeEmitter{}
		ac.SetMatterEventEmitter(emitter)

		write := []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{112233}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: own}}
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: own, NodeID: 112233, FabricFiltered: true})
		if _, err := ac.MatterWrite(ctx, 0x0000, write); err != nil {
			t.Fatalf("MatterWrite: %v", err)
		}

		emitter.mu.Lock()
		got := append([]recordedEvent(nil), emitter.events...)
		emitter.mu.Unlock()
		var removals []core.AccessControlEntryChangedEvent
		for _, ev := range got {
			p, ok := ev.data.(core.AccessControlEntryChangedEvent)
			if !ok {
				t.Fatalf("event data = %T", ev.data)
			}
			if p.ChangeType == acldef.ChangeTypeRemoved {
				removals = append(removals, p)
			}
		}
		if len(removals) != 1 {
			t.Fatalf("Removed events = %d, want 1 (all events %+v)", len(removals), got)
		}
		r := removals[0]
		if r.FabricIndex != own {
			t.Errorf("Removed FabricIndex = %d, want the writing fabric %d", r.FabricIndex, own)
		}
		lv := r.LatestValue
		if lv == nil || lv.FabricIndex != own || lv.Privilege != 3 || lv.Subjects.Null || len(lv.Subjects.Value) != 1 || lv.Subjects.Value[0] != 0x10 {
			t.Errorf("Removed LatestValue = %+v, want the fabric's Operate entry for subject 0x10", lv)
		}
		if l, _ := store.ListACL(context.Background(), other); len(l) != 2 {
			t.Errorf("other fabric's list = %d entries, want 2 untouched", len(l))
		}
	})
}
