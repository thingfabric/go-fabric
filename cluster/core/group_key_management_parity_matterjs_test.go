// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2026 Project CHIP Authors, Apache-2.0.

package core_test

// Behavioural parity for GroupKeyManagement against matter.js HEAD
// packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts.
// Each case names the matter.js function whose outcome it pins.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	mstore "thingfabric.dev/go-fabric/store"
)

func gkmStatus(t *testing.T, err error) contract.Status {
	t.Helper()
	if err == nil {
		return contract.StatusSuccess
	}
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sce.MatterStatusCode()
}

func TestGroupKeyManagementParityMatterJS(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	write := func(gkm *core.GroupKeyManagement, id uint16, policy uint8) error {
		_, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(keySet{
			GroupKeySetID: id, EpochKey0: make([]byte, 16), EpochStartTime0: 1, GroupKeyMulticastPolicy: policy,
		}))
		return err
	}

	t.Run("keySetWrite ignores GroupKeyMulticastPolicy (452d6f5c)", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		if err := write(gkm, 7, 1 /* AllNodes */); err != nil {
			t.Fatalf("KeySetWrite with AllNodes policy: %v", err)
		}
	})

	t.Run("keySetRead reports PerGroupID", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		if err := write(gkm, 7, 1); err != nil {
			t.Fatal(err)
		}
		resp, err := gkm.MatterInvoke(ctx, 0x01, gkmdef.KeySetReadRequest{GroupKeySetId: 7})
		if err != nil {
			t.Fatal(err)
		}
		got := resp.(gkmdef.KeySetReadResponse).GroupKeySet
		if got.GroupKeyMulticastPolicy == nil || *got.GroupKeyMulticastPolicy != gkmdef.GroupKeyMulticastPolicyPerGroupId || !got.EpochKey0.Null {
			t.Fatalf("KeySetRead = %+v, want PerGroupID and no key", got)
		}
	})

	t.Run("keySetReadAllIndices lists key set 0 first", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		for _, id := range []uint16{9, 3} {
			if err := write(gkm, id, 0); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := gkm.MatterInvoke(ctx, 0x04, nil)
		if err != nil {
			t.Fatal(err)
		}
		// matter.js lists the written key sets in write order, the store
		// in id order; the list is a set, only key set 0 leading is pinned.
		got := resp.(gkmdef.KeySetReadAllIndicesResponse).GroupKeySetIds
		if len(got) != 3 || got[0] != 0 || !slices.Contains(got, 3) || !slices.Contains(got, 9) {
			t.Fatalf("GroupKeySetIDs = %v, want 0 followed by 3 and 9", got)
		}
	})

	t.Run("keySetWrite counts the implicit IPK against maxGroupKeysPerFabric", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore(), MaxGroupKeysPerFabric: 2})
		if err := write(gkm, 1, 0); err != nil {
			t.Fatalf("first key set: %v", err)
		}
		if got := gkmStatus(t, write(gkm, 2, 0)); got != contract.StatusResourceExhausted {
			t.Fatalf("second key set at cap 2 = %v, want ResourceExhausted", got)
		}
	})

	t.Run("#validateGroupKeyMap", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			max  uint16
			list []gkmdef.GroupKeyMapStruct
			want contract.Status
		}{
			{"group id 0 is not operational", 0, []gkmdef.GroupKeyMapStruct{{GroupId: 0, GroupKeySetId: 1}}, contract.StatusInvalidAction},
			{"universal group id is not operational", 0, []gkmdef.GroupKeyMapStruct{{GroupId: 0xFF00, GroupKeySetId: 1}}, contract.StatusInvalidAction},
			{"duplicate group id", 0, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 1}, {GroupId: 5, GroupKeySetId: 2}}, contract.StatusConstraintError},
			{"more groups than maxGroupsPerFabric", 1, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 1}, {GroupId: 6, GroupKeySetId: 1}}, contract.StatusResourceExhausted},
			{"application group ids within the cap", 2, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 1}, {GroupId: 0xFEFF, GroupKeySetId: 1}}, contract.StatusSuccess},
			// GroupKeyMapStruct.GroupKeySetId carries "1 to 65535"
			// (group-key-management.element.ts:109); matter.js validates
			// every entry as the list accepts it (ListManager.ts:367-375),
			// before the $Changing reactor runs #validateGroupKeyMap, so the
			// key set's ConstraintError wins over the other entries' rules.
			{"key set 0 (the IPK) cannot be mapped", 0, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 0}}, contract.StatusConstraintError},
			{"key set constraint before the group id rule", 0, []gkmdef.GroupKeyMapStruct{{GroupId: 0, GroupKeySetId: 1}, {GroupId: 5, GroupKeySetId: 0}}, contract.StatusConstraintError},
		}
		for _, tc := range cases {
			fs := newFakeStore()
			gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs, MaxGroupsPerFabric: tc.max})
			if err := write(gkm, 1, 0); err != nil {
				t.Fatal(err)
			}
			if err := write(gkm, 2, 0); err != nil {
				t.Fatal(err)
			}
			if got := gkmStatus(t, func() error { _, err := gkm.MatterWrite(ctx, 0x0000, tc.list); return err }()); got != tc.want {
				t.Errorf("%s: status %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	// GroupcastServer #setGroupKeyMapping writes groupKeyMap, so the entry
	// meets the same "1 to 65535" constraint (group-key-management.element.ts:109).
	t.Run("a Groupcast binding to key set 0 is refused", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		if got := gkmStatus(t, gkm.CheckGroupKeyMapping(ctx, 1, 5, 0)); got != contract.StatusConstraintError {
			t.Fatalf("binding to key set 0 = %v, want ConstraintError", got)
		}
		if got := gkmStatus(t, gkm.CheckGroupKeyMapping(ctx, 1, 5, 1)); got != contract.StatusSuccess {
			t.Fatalf("binding to key set 1 = %v, want Success", got)
		}
	})
}

// TestGroupKeyMapWriteWithoutAccessingFabricIsUnsupportedAccess pins that an
// IM write of the fabric-scoped GroupKeyMap list without an accessing
// fabric (a PASE session before AddNOC has none) answers UnsupportedAccess and
// stores nothing — whatever FabricIndex the entries carry. Parity: chip
// src/app/WriteHandler.cpp:804-810 at 043d5633 and matter.js
// packages/protocol/src/action/server/AccessControl.ts:358-365 at effbe2151
// (authorizeWrite, "No accessing fabric", Status.UnsupportedAccess). A
// local write (contract.InternalSubject) has no fabric and is refused too;
// that is the module's own, matter.js lets a local actor write
// (AccessControl.ts:359-361, hasLocalActor).
func TestGroupKeyMapWriteWithoutAccessingFabricIsUnsupportedAccess(t *testing.T) {
	t.Parallel()
	keySet := func(t *testing.T, gkm *core.GroupKeyManagement, fabric datatype.FabricIndex) {
		t.Helper()
		if _, err := gkm.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x00, keySetWrite(keySet{
			GroupKeySetID: 1, EpochKey0: make([]byte, 16), EpochStartTime0: 1,
		})); err != nil {
			t.Fatal(err)
		}
	}
	mappings := func(t *testing.T, fs *fakeStore) int {
		t.Helper()
		n := 0
		for fabric := range 4 {
			list, err := fs.ListGroupKeyMappings(context.Background(), datatype.FabricIndex(fabric))
			if err != nil {
				t.Fatal(err)
			}
			n += len(list)
		}
		return n
	}

	t.Run("a request without a fabric", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs})
		keySet(t, gkm, 1)
		noFabric := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
		for _, list := range [][]gkmdef.GroupKeyMapStruct{
			{},
			{{GroupId: 5, GroupKeySetId: 1}},
			{{GroupId: 5, GroupKeySetId: 1, FabricIndex: 1}},
		} {
			if got := gkmStatus(t, func() error { _, err := gkm.MatterWrite(noFabric, 0x0000, list); return err }()); got != contract.StatusUnsupportedAccess {
				t.Errorf("GroupKeyMap write %+v without accessing fabric: status %v, want UnsupportedAccess", list, got)
			}
		}
		if n := mappings(t, fs); n != 0 {
			t.Errorf("%d mappings stored, want 0", n)
		}
	})

	t.Run("a local write without any fabric", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs})
		if got := gkmStatus(t, func() error {
			_, err := gkm.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, []gkmdef.GroupKeyMapStruct{})
			return err
		}()); got != contract.StatusUnsupportedAccess {
			t.Errorf("local GroupKeyMap write without a fabric: status %v, want UnsupportedAccess", got)
		}
		if n := mappings(t, fs); n != 0 {
			t.Errorf("%d mappings stored, want 0", n)
		}
	})
}

// TestParityMatterJS_KeySetWriteDisablesBeforeTheChecks pins the order of
// matter.js's KeySetWrite since 8f562cda9: an epoch slot whose start time
// is MAX_64BIT_TIME is disabled first, its start time and key null
// (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:437-448
// at effbe2151), and the checks read the key set so disabled (:450-497),
// before the budget (:512-519). A disabled first slot is INVALID_COMMAND
// (its key or its start time is missing, :461-463) and stores
// nothing; a disabled slot 1 or 2 is an absent slot, so a null key beside
// it is accepted and a slot 2 that needs slot 1 is refused. The order is
// that of matter.js's handler and unit test, which pass the raw sentinel;
// on the wire matter.js's decode adds the epoch offset and the rule never
// holds (BD-Matter-GKM-MaxEpochStartDisablesSlot).
func TestParityMatterJS_KeySetWriteDisablesBeforeTheChecks(t *testing.T) {
	t.Parallel()
	const max64 = uint64(0xFFFFFFFFFFFFFFFF)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	// GroupKeyManagementServerTest.ts "FabricGroups sync" › "refuses a key
	// set whose first epoch key is disabled": INVALID_COMMAND, nothing in
	// the state and nothing in the fabric's group state.
	t.Run("refuses a key set whose first epoch key is disabled", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 0xA}); err != nil {
			t.Fatal(err)
		}
		// Group 5 is mapped to key set 7, so the group state shows whether
		// it took key set 7.
		if err := fs.SetGroupKeyMapping(context.Background(), mstore.GroupKeyMapping{FabricIndex: 1, GroupID: 5, GroupKeySetID: 7}); err != nil {
			t.Fatal(err)
		}
		mgr, err := groups.NewManager(fs, nil)
		if err != nil {
			t.Fatal(err)
		}
		gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs, Groups: mgr})
		if err != nil {
			t.Fatal(err)
		}
		gks := validCoreKeySet(7)
		gks.EpochStartTime0 = max64
		_, err = gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks))
		if gkmStatus(t, err) != contract.StatusInvalidCommand || !strings.Contains(err.Error(), "EpochKey0 or EpochStartTime0 is missing") {
			t.Fatalf("KeySetWrite: %v, want INVALID_COMMAND \"EpochKey0 or EpochStartTime0 is missing\"", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 7); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Fatalf("GetGroupKeySet after the refusal: %v, want ErrGroupKeySetNotFound", err)
		}
		if held, err := mgr.HasUsableKey(context.Background(), 1, 5); held || err != nil {
			t.Fatalf("group state holds key set 7 after the refusal (%v, %v), want not", held, err)
		}
	})

	t.Run("a disabled first slot leaves an existing key set as it was", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs})
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(validCoreKeySet(7))); err != nil {
			t.Fatalf("first KeySetWrite: %v", err)
		}
		before, err := fs.GetGroupKeySet(context.Background(), 1, 7)
		if err != nil {
			t.Fatalf("GetGroupKeySet: %v", err)
		}
		gks := validCoreKeySet(7)
		gks.EpochStartTime0 = max64
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusInvalidCommand {
			t.Fatalf("KeySetWrite: %v, want INVALID_COMMAND", err)
		}
		after, err := fs.GetGroupKeySet(context.Background(), 1, 7)
		if err != nil {
			t.Fatalf("GetGroupKeySet after the refusal: %v", err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("key set 7 changed by the refused write:\nbefore %+v\nafter  %+v", before, after)
		}
	})

	t.Run("a disabled first slot of a new id on a full fabric is INVALID_COMMAND: the checks come before the budget", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		// The implicit IPK and key set 7 fill a budget of 2.
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs, MaxGroupKeysPerFabric: 2})
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(validCoreKeySet(7))); err != nil {
			t.Fatalf("first KeySetWrite: %v", err)
		}
		gks := validCoreKeySet(8)
		gks.EpochStartTime0 = max64
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusInvalidCommand {
			t.Fatalf("KeySetWrite: %v, want INVALID_COMMAND", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 8); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Fatalf("GetGroupKeySet after the refusal: %v, want ErrGroupKeySetNotFound", err)
		}
	})

	t.Run("a null EpochKey1 with EpochStartTime1 at the sentinel is a disabled slot and accepted", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs})
		req := validKeySet(7)
		req.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: max64}
		if _, err := gkm.MatterInvoke(ctx, 0x00, req); err != nil {
			t.Fatalf("KeySetWrite: %v, want it accepted", err)
		}
		got, err := fs.GetGroupKeySet(context.Background(), 1, 7)
		if err != nil {
			t.Fatalf("GetGroupKeySet: %v", err)
		}
		if got.EpochStart1 != 0 || got.EpochKey1 != nil {
			t.Fatalf("slot 1 stored as %d/%x, want it disabled (0, nil)", got.EpochStart1, got.EpochKey1)
		}
	})

	t.Run("a keyed slot 2 beside a disabled slot 1 is refused", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		gks := validCoreKeySet(7)
		gks.EpochKey1, gks.EpochStartTime1 = make([]byte, 16), max64
		gks.EpochKey2, gks.EpochStartTime2 = make([]byte, 16), 3000
		_, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks))
		if gkmStatus(t, err) != contract.StatusInvalidCommand || !strings.Contains(err.Error(), "EpochKey1 must be set if EpochKey2 is set") {
			t.Fatalf("KeySetWrite: %v, want INVALID_COMMAND \"EpochKey1 must be set if EpochKey2 is set\"", err)
		}
	})

	t.Run("the generated request by pointer is the same request", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		req := validKeySet(7)
		if _, err := gkm.MatterInvoke(ctx, 0x00, &req); err != nil {
			t.Fatalf("KeySetWrite by pointer: %v, want it accepted as by value", err)
		}
	})
}

// commitFailStore is a fakeStore whose key-set writes fail while fail is
// set: the Go counterpart of a transaction that fails at commit.
type commitFailStore struct {
	*fakeStore
	fail atomic.Bool
}

func (s *commitFailStore) UpsertGroupKeySet(ctx context.Context, ks mstore.GroupKeySet) error {
	if s.fail.Load() {
		return errors.New("injected commit failure")
	}
	return s.fakeStore.UpsertGroupKeySet(ctx, ks)
}

func (s *commitFailStore) RemoveGroupKeySet(ctx context.Context, fabric datatype.FabricIndex, id uint16) error {
	if s.fail.Load() {
		return errors.New("injected commit failure")
	}
	return s.fakeStore.RemoveGroupKeySet(ctx, fabric, id)
}

// TestParityMatterJS_FabricGroupsFollowTheCommittedState ports the two
// commit-failure cases of GroupKeyManagementServerTest.ts "FabricGroups
// sync" (matter.js 8f562cda9, at effbe2151) that have a Go counterpart:
// the group state follows what was committed, so a KeySetWrite or
// KeySetRemove whose store write fails leaves the fabric's key sets — in
// the store and in the group state — as they were. matter.js syncs after
// the transaction's conclusion (GroupKeyManagementServer.ts:239-241,
// :315-319); here the group state is reloaded from the store after the
// store took the write ([GroupKeyManagement] syncGroups).
func TestParityMatterJS_FabricGroupsFollowTheCommittedState(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	setup := func(t *testing.T) (*commitFailStore, *groups.Manager, *core.GroupKeyManagement) {
		t.Helper()
		fs := &commitFailStore{fakeStore: newFakeStore()}
		if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 0xA}); err != nil {
			t.Fatal(err)
		}
		if err := fs.SetGroupKeyMapping(context.Background(), mstore.GroupKeyMapping{FabricIndex: 1, GroupID: 5, GroupKeySetID: 7}); err != nil {
			t.Fatal(err)
		}
		mgr, err := groups.NewManager(fs, nil)
		if err != nil {
			t.Fatal(err)
		}
		gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs, Groups: mgr})
		if err != nil {
			t.Fatal(err)
		}
		return fs, mgr, gkm
	}

	t.Run("leaves the key sets of the fabric unchanged when KeySetWrite fails at commit", func(t *testing.T) {
		t.Parallel()
		fs, mgr, gkm := setup(t)
		fs.fail.Store(true)
		if _, err := gkm.MatterInvoke(ctx, 0x00, validKeySet(7)); gkmStatus(t, err) != contract.StatusFailure {
			t.Fatalf("KeySetWrite: %v, want FAILURE", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 7); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Fatalf("GetGroupKeySet: %v, want ErrGroupKeySetNotFound", err)
		}
		if held, err := mgr.HasUsableKey(context.Background(), 1, 5); held || err != nil {
			t.Fatalf("group state holds key set 7 (%v, %v), want not", held, err)
		}
	})

	t.Run("keeps the key set of the fabric when KeySetRemove fails at commit", func(t *testing.T) {
		t.Parallel()
		fs, mgr, gkm := setup(t)
		if _, err := gkm.MatterInvoke(ctx, 0x00, validKeySet(7)); err != nil {
			t.Fatalf("KeySetWrite: %v", err)
		}
		if held, err := mgr.HasUsableKey(context.Background(), 1, 5); !held || err != nil {
			t.Fatalf("group state after KeySetWrite: %v, %v; want key set 7 held", held, err)
		}
		fs.fail.Store(true)
		if _, err := gkm.MatterInvoke(ctx, 0x03, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7}); gkmStatus(t, err) != contract.StatusFailure {
			t.Fatalf("KeySetRemove: %v, want FAILURE", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 7); err != nil {
			t.Fatalf("GetGroupKeySet after the failed remove: %v, want the key set kept", err)
		}
		if held, err := mgr.HasUsableKey(context.Background(), 1, 5); !held || err != nil {
			t.Fatalf("group state after the failed remove: %v, %v; want key set 7 still held", held, err)
		}
	})
}

// TestParityMatterJS_GroupTableNameOfAJoinedGroup: a GroupTable entry
// Groupcast JoinGroup created has no GroupName; one whose name is "" keeps
// it when JoinGroup adds an endpoint; an unnamed group stays unnamed;
// ViewGroup answers "" for it. Mirrors matter.js
// packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:615-650
// (addEndpointForGroup stores the groupName it is given, undefined
// included), packages/node/src/behaviors/groupcast/GroupcastServer.ts:317,
// :326 (JoinGroup passes existing?.groupName) and
// packages/node/src/behaviors/groups/GroupsServer.ts:148 (groupName ?? "")
// at effbe2151; TC-SC-5.1 step 12b (TC_SC_5_1.py:350-351 at connectedhomeip
// 043d5633) reads the joined group's name as absent.
func TestParityMatterJS_GroupTableNameOfAJoinedGroup(t *testing.T) {
	t.Parallel()
	f := newGCFixture(t, 1)
	admin := as(1, 5)
	nameOf := func(gid datatype.GroupID) (*string, bool) {
		for _, e := range f.groupTable(t, 1) {
			if e.GroupId == gid {
				return e.GroupName, true
			}
		}
		return nil, false
	}
	show := func(n *string) string {
		if n == nil {
			return "<absent>"
		}
		return fmt.Sprintf("%q", *n)
	}

	f.join(admin, t, ianaReq(0x0103, []datatype.EndpointNumber{3}, true))
	if name, ok := nameOf(0x0103); !ok || name != nil {
		t.Errorf("joined group: in table %v, name %s; want an entry without a name", ok, show(name))
	}
	f.join(admin, t, ianaReq(0x0103, []datatype.EndpointNumber{1}, false))
	if name, ok := nameOf(0x0103); !ok || name != nil {
		t.Errorf("joined group after a second JoinGroup: name %s, want none", show(name))
	}
	resp, err := f.ep3.MatterInvoke(admin, 0x01, groupsdef.ViewGroupRequest{GroupId: 0x0103})
	if r, ok := resp.(groupsdef.ViewGroupResponse); err != nil || !ok || r.Status != contract.StatusSuccess || r.GroupName != "" {
		t.Errorf("ViewGroup of the joined group = %+v, %v; want Success with \"\"", resp, err)
	}

	if err := f.mgr.AddEndpointForGroup(context.Background(), 1, 0x0104, 2, new("")); err != nil {
		t.Fatal(err)
	}
	f.join(admin, t, ianaReq(0x0104, []datatype.EndpointNumber{1}, false))
	if name, ok := nameOf(0x0104); !ok || name == nil || *name != "" {
		t.Errorf("a group named \"\" after JoinGroup: name %s, want \"\"", show(name))
	}
}
