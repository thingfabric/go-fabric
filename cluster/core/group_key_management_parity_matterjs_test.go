// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

// Behavioural parity for GroupKeyManagement against matter.js HEAD
// packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts.
// Each case names the matter.js function whose outcome it pins.

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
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
		_, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(core.GroupKeySetStruct{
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
		got := resp.(core.KeySetReadResponse).GroupKeySet
		if got.GroupKeyMulticastPolicy != core.GroupKeyMulticastPolicyPerGroupID || got.EpochKey0 != nil {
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
		got := resp.(core.KeySetReadAllIndicesResponse).GroupKeySetIDs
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
			// every entry as the list accepts it (ListManager.ts:379-386),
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
// fabric (a PASE session before AddNOC) answers UnsupportedAccess and stores
// nothing — whatever FabricIndex the entries carry. Parity: chip
// src/app/WriteHandler.cpp:805-811 at 6170af84 and matter.js
// packages/protocol/src/action/server/AccessControl.ts:358-365 at db91886c
// (authorizeWrite, "No accessing fabric", Status.UnsupportedAccess). A
// local write — no request context — has no fabric and is refused too.
func TestGroupKeyMapWriteWithoutAccessingFabricIsUnsupportedAccess(t *testing.T) {
	t.Parallel()
	keySet := func(t *testing.T, gkm *core.GroupKeyManagement, fabric datatype.FabricIndex) {
		t.Helper()
		if _, err := gkm.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x00, keySetWrite(core.GroupKeySetStruct{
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

// TestParityMatterJS_KeySetWriteChecksBeforeTheSentinel pins the order of
// matter.js's KeySetWrite: the request's fields are read into locals
// (packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:294-303
// at db91886c) before the MAX_64BIT_TIME rule nulls a disabled slot of the
// key set it stores (:308-319), and the checks read the locals (:321-357).
// A null EpochKey1 with an EpochStartTime1 of MAX_64BIT_TIME is refused
// INVALID_COMMAND (:335-337). An EpochStartTime0 of MAX_64BIT_TIME with
// EpochKey0 passes the checks (:321, :324) and then fails: the key set it
// stores has no EpochKey0, the fabric's group manager throws
// (packages/protocol/src/groups/FabricGroups.ts:144-146), and the invoke
// answers FAILURE with its transaction rolled back
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:509-520) —
// nothing is stored, and an existing key set of that id stays as it was.
// A new id on a full fabric is RESOURCE_EXHAUSTED first: the budget
// (:373-380) comes before the group manager sees the set (:384) (review of
// PR A, R5 and R7).
func TestParityMatterJS_KeySetWriteChecksBeforeTheSentinel(t *testing.T) {
	t.Parallel()
	const max64 = uint64(0xFFFFFFFFFFFFFFFF)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	t.Run("EpochStartTime0 at the sentinel with its key is FAILURE and stores nothing", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs})
		gks := validCoreKeySet(7)
		gks.EpochStartTime0 = max64
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusFailure {
			t.Fatalf("KeySetWrite: %v, want FAILURE", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 7); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Fatalf("GetGroupKeySet after the FAILURE: %v, want ErrGroupKeySetNotFound", err)
		}
	})

	t.Run("EpochStartTime0 at the sentinel leaves an existing key set as it was", func(t *testing.T) {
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
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusFailure {
			t.Fatalf("KeySetWrite: %v, want FAILURE", err)
		}
		after, err := fs.GetGroupKeySet(context.Background(), 1, 7)
		if err != nil {
			t.Fatalf("GetGroupKeySet after the FAILURE: %v", err)
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("key set 7 changed by the refused write:\nbefore %+v\nafter  %+v", before, after)
		}
	})

	t.Run("a new id at the sentinel on a full fabric is RESOURCE_EXHAUSTED", func(t *testing.T) {
		t.Parallel()
		fs := newFakeStore()
		// The implicit IPK and key set 7 fill a budget of 2.
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: fs, MaxGroupKeysPerFabric: 2})
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(validCoreKeySet(7))); err != nil {
			t.Fatalf("first KeySetWrite: %v", err)
		}
		gks := validCoreKeySet(8)
		gks.EpochStartTime0 = max64
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusResourceExhausted {
			t.Fatalf("KeySetWrite: %v, want RESOURCE_EXHAUSTED", err)
		}
		if _, err := fs.GetGroupKeySet(context.Background(), 1, 8); !errors.Is(err, mstore.ErrGroupKeySetNotFound) {
			t.Fatalf("GetGroupKeySet after the refusal: %v, want ErrGroupKeySetNotFound", err)
		}
	})

	t.Run("an existing id at the sentinel on a full fabric is FAILURE", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore(), MaxGroupKeysPerFabric: 2})
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(validCoreKeySet(7))); err != nil {
			t.Fatalf("first KeySetWrite: %v", err)
		}
		gks := validCoreKeySet(7)
		gks.EpochStartTime0 = max64
		if _, err := gkm.MatterInvoke(ctx, 0x00, keySetWrite(gks)); gkmStatus(t, err) != contract.StatusFailure {
			t.Fatalf("KeySetWrite: %v, want FAILURE", err)
		}
	})

	t.Run("a null EpochKey1 with EpochStartTime1 at the sentinel is refused", func(t *testing.T) {
		t.Parallel()
		gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Store: newFakeStore()})
		req := validKeySet(7)
		req.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: max64}
		if _, err := gkm.MatterInvoke(ctx, 0x00, req); gkmStatus(t, err) != contract.StatusInvalidCommand {
			t.Fatalf("KeySetWrite: %v, want INVALID_COMMAND", err)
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
