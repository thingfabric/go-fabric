// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

func newGKM(t *testing.T) *core.GroupKeyManagement {
	t.Helper()
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	return gkm
}

func TestGKM_ClusterID(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	if got := gkm.MatterDescribe().ID; got != 0x003F {
		t.Fatalf("description ID = 0x%04X, want 0x003F", got)
	}
}

func TestGKM_ClusterRevision(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 4 {
		t.Fatalf("ClusterRevision = %v, want 4 (Matter 1.6.1)", v)
	}
}

func TestGKM_NewGroupKeyManagement_NilStore(t *testing.T) {
	t.Parallel()
	_, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: nil})
	if err == nil {
		t.Fatal("expected error for nil store, got nil")
	}
}

func TestGKM_MaxGroupsPerFabric_Default(t *testing.T) {
	t.Parallel()
	// cfg value 0 → matter.js default 22
	// (GroupKeyManagementServer.ts:789 at 2fc8945be, override maxGroupsPerFabric = 22).
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupsPerFabric: 0})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("MaxGroupsPerFabric: ok=false")
	}
	if v.(uint16) != 22 {
		t.Fatalf("MaxGroupsPerFabric = %d, want 22", v.(uint16))
	}
}

func TestGKM_MaxGroupKeysPerFabric_Default(t *testing.T) {
	t.Parallel()
	// cfg value 0 → matter.js default 20
	// (GroupKeyManagementServer.ts:788 at 2fc8945be, override maxGroupKeysPerFabric = 20).
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupKeysPerFabric: 0})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("MaxGroupKeysPerFabric: ok=false")
	}
	if v.(uint16) != 20 {
		t.Fatalf("MaxGroupKeysPerFabric = %d, want 20", v.(uint16))
	}
}

func TestGKM_ReadMaxGroupsPerFabric(t *testing.T) {
	t.Parallel()
	gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupsPerFabric: 32})
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("MaxGroupsPerFabric: ok=false")
	}
	if v.(uint16) != 32 {
		t.Fatalf("MaxGroupsPerFabric = %d, want 32", v.(uint16))
	}
}

func TestGKM_ReadMaxGroupKeysPerFabric(t *testing.T) {
	t.Parallel()
	gkm, _ := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupKeysPerFabric: 8})
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("MaxGroupKeysPerFabric: ok=false")
	}
	if v.(uint16) != 8 {
		t.Fatalf("MaxGroupKeysPerFabric = %d, want 8", v.(uint16))
	}
}

func TestGKM_ReadGroupKeyMapInitiallyEmpty(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000) // groupKeyMgmtAttrGroupKeyMap
	if !ok {
		t.Fatal("GroupKeyMap: ok=false")
	}
	mappings := v.([]gkmdef.GroupKeyMapStruct)
	if len(mappings) != 0 {
		t.Fatalf("GroupKeyMap initial len=%d, want 0", len(mappings))
	}
}

func TestGKM_ReadGroupTableInitiallyEmpty(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001) // groupKeyMgmtAttrGroupTable
	if !ok {
		t.Fatal("GroupTable: ok=false")
	}
	table := v.([]gkmdef.GroupInfoMapStruct)
	if len(table) != 0 {
		t.Fatalf("GroupTable initial len=%d, want 0", len(table))
	}
}

// TestGKM_NoAccessingFabricScopesNoCommand: KeySetReadAllIndices without an
// accessing fabric answers UnsupportedAccess; the server has no setter that
// scopes one.
func TestGKM_NoAccessingFabricScopesNoCommand(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	for _, ctx := range []context.Context{context.Background(), fabricCtx(0)} {
		_, err := gkm.MatterInvoke(ctx, 0x04 /*KeySetReadAllIndices*/, nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedAccess {
			t.Errorf("KeySetReadAllIndices without an accessing fabric: %v, want UnsupportedAccess", err)
		}
	}
}

func TestGKM_InvokeWithoutFabric_Fails(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	// No accessing fabric → error.
	_, err := gkm.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x04, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedAccess {
		t.Fatalf("invoke without active fabric: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedAccess)
	}
}

func TestGKM_KeySetWriteAndRead_RoundTrip(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := context.Background()

	req := keySetWrite(keySet{
		GroupKeySetID:          42,
		GroupKeySecurityPolicy: 0,
		EpochKey0:              make([]byte, 16), // 16-byte AES-128 key per spec
		EpochStartTime0:        100,
	})
	_, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00 /*KeySetWrite*/, req)
	if err != nil {
		t.Fatalf("KeySetWrite: %v", err)
	}

	resp, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x01 /*KeySetRead*/, gkmdef.KeySetReadRequest{GroupKeySetId: 42})
	if err != nil {
		t.Fatalf("KeySetRead: %v", err)
	}

	kr := resp.(gkmdef.KeySetReadResponse)
	if kr.GroupKeySet.GroupKeySetId != 42 {
		t.Errorf("GroupKeySetID = %d, want 42", kr.GroupKeySet.GroupKeySetId)
	}
	if kr.GroupKeySet.GroupKeySecurityPolicy != 0 {
		t.Errorf("GroupKeySecurityPolicy = %d, want 0", kr.GroupKeySet.GroupKeySecurityPolicy)
	}
	// Per spec, epoch keys must be nil in the response.
	if !kr.GroupKeySet.EpochKey0.Null {
		t.Errorf("EpochKey0 must be nil in response, got %v", kr.GroupKeySet.EpochKey0)
	}
	if !kr.GroupKeySet.EpochKey1.Null {
		t.Errorf("EpochKey1 must be nil in response, got %v", kr.GroupKeySet.EpochKey1)
	}
	if !kr.GroupKeySet.EpochKey2.Null {
		t.Errorf("EpochKey2 must be nil in response, got %v", kr.GroupKeySet.EpochKey2)
	}
}

func TestGKM_KeySetRead_Miss(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	_, err := gkm.MatterInvoke(fabricCtx(1), 0x01, gkmdef.KeySetReadRequest{GroupKeySetId: 9999})
	// matter.js GroupKeyManagementServer.ts:524-538 at 2fc8945be: NotFound.
	if got := statusOf(err); got != contract.StatusNotFound {
		t.Fatalf("KeySetRead miss: %v (status 0x%02X), want NOT_FOUND", err, got)
	}
}

// TestGKM_KeySetRead_IPKWithoutARow: on a store that holds no row for key
// set 0 (a fabric added before AddNOC wrote one) the key set
// KeySetReadAllIndices lists can be read, as matter.js answers it from the
// fabric (GroupKeyManagementServer.ts:531-537 at 2fc8945be, the values of
// FabricGroups.ts:45-60).
func TestGKM_KeySetRead_IPKWithoutARow(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	resp, err := gkm.MatterInvoke(fabricCtx(1), gkmdef.CmdKeySetReadAllIndices, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ids := resp.(gkmdef.KeySetReadAllIndicesResponse).GroupKeySetIds; !slices.Equal(ids, []uint16{0}) {
		t.Fatalf("KeySetReadAllIndices = %v, want key set 0", ids)
	}
	resp, err = gkm.MatterInvoke(fabricCtx(1), gkmdef.CmdKeySetRead, gkmdef.KeySetReadRequest{GroupKeySetId: 0})
	if err != nil {
		t.Fatalf("KeySetRead(0): %v", err)
	}
	ks := resp.(gkmdef.KeySetReadResponse).GroupKeySet
	if ks.GroupKeySetId != 0 || ks.GroupKeySecurityPolicy != 0 || ks.EpochStartTime0 != spec.ValueOf[uint64](0) ||
		!ks.EpochKey0.Null || !ks.EpochKey1.Null || !ks.EpochKey2.Null || !ks.EpochStartTime1.Null || !ks.EpochStartTime2.Null {
		t.Errorf("KeySetRead(0) = %+v, want the IPK's key set without a key", ks)
	}
}

func TestGKM_KeySetRemove(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := context.Background()

	// Write first.
	_, _ = gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWrite(keySet{GroupKeySetID: 7, EpochKey0: make([]byte, 16), EpochStartTime0: 1}))

	// Remove.
	_, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x03, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7})
	if err != nil {
		t.Fatalf("KeySetRemove: %v", err)
	}

	// Read after remove must miss.
	_, err = gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x01, gkmdef.KeySetReadRequest{GroupKeySetId: 7})
	if got := statusOf(err); got != contract.StatusNotFound {
		t.Fatalf("KeySetRead after remove: %v (status 0x%02X), want NOT_FOUND", err, got)
	}
}

// TestGKM_KeySetRead_NotFoundStatusCode pins that KeySetRead of a group
// key set id that was never written returns a typed [im.StatusCodeError]
// mapping to NotFound (0x8b), not a generic error. Mirrors matter.js
// GroupKeyManagementServer.ts throwing Status.NotFound for a missing
// GroupKeySetID.
func TestGKM_KeySetRead_NotFoundStatusCode(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)

	_, err := gkm.MatterInvoke(fabricCtx(1), 0x01 /*KeySetRead*/, gkmdef.KeySetReadRequest{GroupKeySetId: 9999})
	if err == nil {
		t.Fatal("KeySetRead of never-written id: expected error, got nil")
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	var sc statusCoder
	if !errors.As(err, &sc) {
		t.Fatalf("KeySetRead error %v does not implement MatterStatusCode()", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusNotFound {
		t.Errorf("MatterStatusCode() = 0x%02X, want 0x%02X (NotFound)", uint8(got), uint8(contract.StatusNotFound))
	}
}

// TestGKM_KeySetRemove_NotFoundStatusCode pins that KeySetRemove of a
// group key set id that was never written returns a typed
// [im.StatusCodeError] mapping to NotFound (0x8b) instead of succeeding
// silently. id 0 is the IPK and is rejected for a different reason
// (InvalidCommand), so this uses a non-zero id.
func TestGKM_KeySetRemove_NotFoundStatusCode(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)

	_, err := gkm.MatterInvoke(fabricCtx(1), 0x03 /*KeySetRemove*/, gkmdef.KeySetRemoveRequest{GroupKeySetId: 55})
	if err == nil {
		t.Fatal("KeySetRemove of never-written id: expected error, got nil")
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	var sc statusCoder
	if !errors.As(err, &sc) {
		t.Fatalf("KeySetRemove error %v does not implement MatterStatusCode()", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusNotFound {
		t.Errorf("MatterStatusCode() = 0x%02X, want 0x%02X (NotFound)", uint8(got), uint8(contract.StatusNotFound))
	}
}

func TestGKM_KeySetReadAllIndices(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := context.Background()

	for _, id := range []uint16{10, 20, 30} {
		_, _ = gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWrite(keySet{GroupKeySetID: id, EpochKey0: make([]byte, 16), EpochStartTime0: 1}))
	}

	resp, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x04, nil)
	if err != nil {
		t.Fatalf("KeySetReadAllIndices: %v", err)
	}
	// Key set 0 (the IPK) is always listed first, whether or not the
	// store holds a row for it — matter.js keySetReadAllIndices
	// (`groupKeySetIds.unshift(0)`).
	allResp := resp.(gkmdef.KeySetReadAllIndicesResponse)
	got := append([]uint16(nil), allResp.GroupKeySetIds...)
	if len(got) == 0 || got[0] != 0 {
		t.Fatalf("GroupKeySetIDs = %v, want key set 0 first", got)
	}
	slices.Sort(got[1:]) // the fake store does not order its rows
	if want := []uint16{0, 10, 20, 30}; !slices.Equal(got, want) {
		t.Fatalf("GroupKeySetIDs = %v, want %v", allResp.GroupKeySetIds, want)
	}
}

func TestGKM_WriteGroupKeyMap(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})

	mappings := []gkmdef.GroupKeyMapStruct{
		{GroupId: 100, GroupKeySetId: 1, FabricIndex: 2},
		{GroupId: 200, GroupKeySetId: 2, FabricIndex: 2},
	}
	if _, err := gkm.MatterWrite(ctx, 0x0000, mappings); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap: %v", err)
	}

	v, ok := gkm.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0x0000)
	if !ok {
		t.Fatal("GroupKeyMap: ok=false after write")
	}
	got := v.([]gkmdef.GroupKeyMapStruct)
	if len(got) != 2 {
		t.Fatalf("GroupKeyMap len=%d, want 2", len(got))
	}
}

// TestGKM_WriteGroupKeyMap_StampsTheAccessingFabric pins that the
// FabricIndex a client puts on a GroupKeyMapStruct is raw input, not a
// scope: the write lands on the accessing fabric whatever the wire said.
//
// matter.js injects the accessing fabric into every fabric-scoped struct
// before the behaviour sees it
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484,
// unconditionally on a write, overwriting via
// packages/types/src/tlv/TlvObject.ts:309-313), and
// GroupKeyManagementServer.ts:344-399 at 2fc8945be #validateGroupKeyMap never
// compares an entry's fabricIndex with the session. AccessControl in this
// package stamps the writer's fabric for the same reason
// (access_control.go MatterWrite). connectedhomeip's generated structs
// leave the field out of a write (EncodeForWrite,
// src/app/zap-templates/partials/cluster-objects-struct.zapt:70-73 at
// 043d5633), so it decodes as 0; refusing that would fail the whole write.
func TestGKM_WriteGroupKeyMap_StampsTheAccessingFabric(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})

	mappings := []gkmdef.GroupKeyMapStruct{
		{GroupId: 100, GroupKeySetId: 1, FabricIndex: 2}, // foreign index on the wire
		{GroupId: 200, GroupKeySetId: 1, FabricIndex: 0}, // field omitted on the wire
	}
	if _, err := gkm.MatterWrite(ctx, 0x0000, mappings); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap with client-supplied FabricIndex: %v", err)
	}

	v, ok := gkm.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0000)
	if !ok {
		t.Fatal("GroupKeyMap: ok=false after write")
	}
	got := v.([]gkmdef.GroupKeyMapStruct)
	if len(got) != 2 {
		t.Fatalf("GroupKeyMap len=%d, want 2 (both entries stored on the accessing fabric)", len(got))
	}
	for _, m := range got {
		if m.FabricIndex != 1 {
			t.Errorf("GroupID %d stored with FabricIndex %d, want 1 (the accessing fabric)", m.GroupId, m.FabricIndex)
		}
	}
}

func TestGKM_Write_ReadOnly(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	_, err := gkm.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001 /*GroupTable — read-only*/, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("write to read-only GroupTable: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

func TestGKM_KeySetWriteValidation(t *testing.T) {
	t.Parallel()

	// key0 is a valid 16-byte epoch key used throughout the table cases.
	key0 := []byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10,
	}
	key1 := []byte{
		0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
		0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f, 0x20,
	}
	key2 := []byte{
		0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28,
		0x29, 0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f, 0x30,
	}

	const max64 = uint64(0xFFFFFFFFFFFFFFFF)

	cases := []struct {
		name          string
		gks           keySet
		wantError     bool
		wantSubstring string
	}{
		// ── Rejection cases ──────────────────────────────────────────────
		{
			name: "rule1_key0_empty",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              nil, // empty
				EpochStartTime0:        100,
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule1_starttime0_zero",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        0, // zero
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule2_starttime0_equals_ipk_default",
			// the IPK's start time is 0. The server refuses a missing
			// EpochKey0 and a start time at or below it in one check, so
			// this is rule1_starttime0_zero's request again; matter.js
			// keeps the two apart (GroupKeyManagementServer.ts:461-467).
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        0, // <= the IPK's start time
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule3_key1_set_starttime1_zero",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              key1,
				EpochStartTime1:        0, // missing
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule3_key1_set_starttime1_not_greater_than_starttime0",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        200,
				EpochKey1:              key1,
				EpochStartTime1:        100, // <= EpochStartTime0
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule4_starttime1_set_key1_missing",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              nil, // missing
				EpochStartTime1:        200, // set without key
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule5_key2_set_key1_missing",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              nil, // missing
				EpochStartTime1:        0,
				EpochKey2:              key2, // set without key1
				EpochStartTime2:        300,
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule6_key2_set_starttime2_not_greater_than_starttime1",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              key1,
				EpochStartTime1:        200,
				EpochKey2:              key2,
				EpochStartTime2:        150, // <= EpochStartTime1
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule7_starttime2_set_key2_missing",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              key1,
				EpochStartTime1:        200,
				EpochKey2:              nil, // missing
				EpochStartTime2:        300, // set without key
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},
		{
			name: "rule8_security_policy_not_trust_first",
			gks: keySet{
				GroupKeySecurityPolicy: 1, // only TrustFirst (0) is accepted
				EpochKey0:              key0,
				EpochStartTime0:        100,
			},
			wantError:     true,
			wantSubstring: "invalid command argument",
		},

		// ── Success cases ─────────────────────────────────────────────────
		{
			name: "accept_minimal_key0_only",
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        1,
			},
			wantError: false,
		},
		{
			name: "accept_max64_disables_slot1",
			// EpochStartTime1 == max64 disables slot 1 → treated as absent.
			// Even though EpochKey1 is set in the request, the sentinel
			// nulls it out before validation runs.
			gks: keySet{
				GroupKeySecurityPolicy: 0,
				EpochKey0:              key0,
				EpochStartTime0:        100,
				EpochKey1:              key1, // will be nulled by sentinel
				EpochStartTime1:        max64,
			},
			wantError: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gkm := newGKM(t)
			_, err := gkm.MatterInvoke(
				fabricCtx(1),
				0x00, // KeySetWrite
				keySetWrite(tc.gks),
			)
			if tc.wantError {
				if specserver.StatusOf(err) != contract.StatusInvalidCommand {
					t.Fatalf("KeySetWrite: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusInvalidCommand)
				}
				if tc.wantSubstring != "" && !containsStr(err.Error(), tc.wantSubstring) {
					t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSubstring)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// keySetWriteFields builds a minimally valid KeySetWriteRequest for
// budget tests — only GroupKeySetID varies; EpochKey0/EpochStartTime0
// satisfy the mandatory-field validation so the request reaches
// enforceKeySetBudget.
func keySetWriteFields(id uint16) gkmdef.KeySetWriteRequest {
	return keySetWrite(keySet{
		GroupKeySetID:          id,
		GroupKeySecurityPolicy: 0, // TrustFirst
		EpochKey0:              make([]byte, 16),
		EpochStartTime0:        1,
	})
}

// mustBeResourceExhausted fails the test unless err is a typed
// [im.StatusCodeError] mapping to ResourceExhausted (0x89). Follows the
// statusCoder pattern used by TestGKM_KeySetRead_NotFoundStatusCode /
// TestGKM_KeySetRemove_NotFoundStatusCode above.
func mustBeResourceExhausted(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	type statusCoder interface{ MatterStatusCode() contract.Status }
	var sc statusCoder
	if !errors.As(err, &sc) {
		t.Fatalf("error %v does not implement MatterStatusCode()", err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusResourceExhausted {
		t.Errorf("MatterStatusCode() = 0x%02X, want 0x%02X (ResourceExhausted)", uint8(got), uint8(contract.StatusResourceExhausted))
	}
}

// TestGKM_KeySetWriteBudget_CapReached pins that KeySetWrite ADD
// operations succeed up to MaxGroupKeysPerFabric key sets and that the
// write which would push the fabric over the cap fails with a typed
// [im.StatusCodeError] mapping to ResourceExhausted (0x89), not a
// generic error. Mirrors matter.js
// GroupKeyManagementServer.ts:510-521 at 2fc8945be, which counts the fabric's
// persisted key sets (state entries + 1 for the implicit IPK key set
// 0) and rejects once that count reaches maxGroupKeysPerFabric.
func TestGKM_KeySetWriteBudget_CapReached(t *testing.T) {
	t.Parallel()
	const budgetCap = 3
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupKeysPerFabric: budgetCap})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	ctx := context.Background()

	// Writes up to the cap must all succeed. The implicit IPK key set 0
	// occupies one slot of the cap, so a cap of three leaves room for two
	// written key sets.
	for _, id := range []uint16{1, 2} {
		if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00 /*KeySetWrite*/, keySetWriteFields(id)); err != nil {
			t.Fatalf("KeySetWrite id=%d: unexpected error: %v", id, err)
		}
	}

	// The next ADD (a new, third written id) must be rejected: written
	// key sets + the IPK == cap already.
	_, err = gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWriteFields(3))
	mustBeResourceExhausted(t, err)
}

// TestGKM_KeySetWriteBudget_UpdateAtCapSucceeds pins that an UPDATE of
// an already-existing key set id is always allowed, even when the
// fabric is already at its MaxGroupKeysPerFabric cap — only ADDing a
// new id is budget-limited. Mirrors matter.js
// GroupKeyManagementServer.ts:503-509 at 2fc8945be (existingIndex !== -1 branch
// updates in place, bypassing the budget check entirely).
func TestGKM_KeySetWriteBudget_UpdateAtCapSucceeds(t *testing.T) {
	t.Parallel()
	const budgetCap = 3
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupKeysPerFabric: budgetCap})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	ctx := context.Background()

	for _, id := range []uint16{1, 2} {
		if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWriteFields(id)); err != nil {
			t.Fatalf("KeySetWrite id=%d: unexpected error: %v", id, err)
		}
	}

	// Re-writing an existing id (an UPDATE, not an ADD) at the cap must
	// still succeed.
	if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWriteFields(2)); err != nil {
		t.Fatalf("KeySetWrite update of existing id=2 at cap: unexpected error: %v", err)
	}

	// A genuinely new id at the cap must still be rejected.
	_, err = gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, keySetWriteFields(9))
	mustBeResourceExhausted(t, err)
}

// TestGKM_KeySetWriteBudget_CrossFabricIsolation pins that the budget
// is enforced per fabric: a fabric already at its cap must not block a
// different fabric's KeySetWrite. Mirrors matter.js
// GroupKeyManagementServer.ts:512-519, which filters
// state.groupKeySets by fabricIndex before counting — the same
// per-fabric scoping [GroupStoreFacade.ListGroupKeySets] applies here.
func TestGKM_KeySetWriteBudget_CrossFabricIsolation(t *testing.T) {
	t.Parallel()
	const budgetCap = 3
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore(), MaxGroupKeysPerFabric: budgetCap})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	ctxA := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	ctxB := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})

	// Fill fabric A to its cap (two written key sets + the implicit IPK).
	for _, id := range []uint16{1, 2} {
		if _, err := gkm.MatterInvoke(ctxA, 0x00, keySetWriteFields(id)); err != nil {
			t.Fatalf("fabric A KeySetWrite id=%d: unexpected error: %v", id, err)
		}
	}
	// Fabric A is now exhausted.
	_, err = gkm.MatterInvoke(ctxA, 0x00, keySetWriteFields(3))
	mustBeResourceExhausted(t, err)

	// Fabric B, still empty, must accept its own writes.
	if _, err := gkm.MatterInvoke(ctxB, 0x00, keySetWriteFields(1)); err != nil {
		t.Fatalf("fabric B KeySetWrite id=1: unexpected error, cross-fabric budget leaked: %v", err)
	}
}

// containsStr reports whether sub is within s.
func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || sub == "" ||
		func() bool {
			for i := 0; i <= len(s)-len(sub); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		}())
}

// ─── GroupKeyMap fabric-filter ────────────────────────────────────────────────

// TestGKM_MatterReadFiltered_GroupKeyMap_FabricScoped verifies that a
// fabric-filtered MatterRead of GroupKeyMap returns only the mappings for
// the fabric carried in the IM context, not those belonging to a different
// fabric.
//
// Mirrors matter.js's fabric-filtered read of a fabric-scoped list
// (createProxy,
// packages/node/src/behavior/state/managed/values/ListManager.ts:615-634; the
// entries of the session's fabric, #isVisible, ListManager.ts:498-504, at
// 2fc8945be).
func TestGKM_MatterReadFiltered_GroupKeyMap_FabricScoped(t *testing.T) {
	t.Parallel()

	fs := newFakeStore()
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}

	// Pre-populate a KeySet and a mapping for fabric 2.
	ksBuf := keySetWrite(keySet{
		GroupKeySetID:          1,
		GroupKeySecurityPolicy: 0, // TrustFirst
		EpochKey0:              make([]byte, 16),
		EpochStartTime0:        1000,
	})
	ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
	if _, err := gkm.MatterInvoke(ctx2, 0x00 /* KeySetWrite */, ksBuf); err != nil {
		t.Fatalf("KeySetWrite fabric 2: %v", err)
	}
	// Write GroupKeyMap for fabric 2 using MatterWrite.
	if _, err := gkm.MatterWrite(ctx2, 0x0000, []gkmdef.GroupKeyMapStruct{
		{GroupId: 10, GroupKeySetId: 1, FabricIndex: 2},
	}); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap fabric 2: %v", err)
	}

	// Also write a mapping for fabric 3.
	ksBuf3 := keySetWrite(keySet{
		GroupKeySetID:          2,
		GroupKeySecurityPolicy: 0,
		EpochKey0:              make([]byte, 16),
		EpochStartTime0:        2000,
	})
	ctx3 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	if _, err := gkm.MatterInvoke(ctx3, 0x00, ksBuf3); err != nil {
		t.Fatalf("KeySetWrite fabric 3: %v", err)
	}
	if _, err := gkm.MatterWrite(ctx3, 0x0000, []gkmdef.GroupKeyMapStruct{
		{GroupId: 20, GroupKeySetId: 2, FabricIndex: 3},
	}); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap fabric 3: %v", err)
	}

	// The fabric-filtered read for fabric 2 must return only fabric-2 entries.
	v2, ok := gkm.MatterRead(ctx2, 0x0000)
	if !ok {
		t.Fatal("fabric-filtered MatterRead fabric 2 GroupKeyMap: ok=false")
	}
	list2, isSlice := v2.([]gkmdef.GroupKeyMapStruct)
	if !isSlice {
		t.Fatalf("fabric-filtered MatterRead returned %T, want []GroupKeyMapStruct", v2)
	}
	if len(list2) != 1 || list2[0].GroupId != 10 {
		t.Errorf("fabric 2: got %v, want [{GroupID:10 ...}]", list2)
	}

	// The fabric-filtered read for fabric 3 must return only fabric-3 entries.
	v3, ok := gkm.MatterRead(ctx3, 0x0000)
	if !ok {
		t.Fatal("fabric-filtered MatterRead fabric 3 GroupKeyMap: ok=false")
	}
	list3 := v3.([]gkmdef.GroupKeyMapStruct)
	if len(list3) != 1 || list3[0].GroupId != 20 {
		t.Errorf("fabric 3: got %v, want [{GroupID:20 ...}]", list3)
	}
}

// TestGKM_MatterRead_GroupKeyMap_FabricZeroFallback verifies that
// MatterRead (no request behind it) returns an empty list when the store
// holds no mapping.
func TestGKM_MatterRead_GroupKeyMap_FabricZeroFallback(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	v, ok := gkm.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("MatterRead GroupKeyMap: ok=false")
	}
	list, isSlice := v.([]gkmdef.GroupKeyMapStruct)
	if !isSlice {
		t.Fatalf("MatterRead returned %T, want []GroupKeyMapStruct", v)
	}
	if len(list) != 0 {
		t.Errorf("expected empty list for fabric 0, got %d entries", len(list))
	}
}

func TestGroupKeyMgmt_MatterDataVersion(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	_ = gkm.MatterDataVersion() // must not panic
}

func TestGroupKeyMgmt_MatterReportable(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	list := gkm.MatterDescribe().Reportable
	if !slices.Contains(list, datatype.AttributeID(0x0001)) {
		t.Errorf("description Reportable = %v, missing GroupTable (0x0001)", list)
	}
	// GroupKeyMap carries quality "N C" (group-key-management.element.ts:30
	// at 2fc8945be): changesOmitted, so matter.js does not report its
	// changes (#configureEventSuppression, ServerBehaviorBacking.ts:228-245).
	if slices.Contains(list, datatype.AttributeID(0x0000)) {
		t.Errorf("description Reportable = %v, lists GroupKeyMap (0x0000), a changesOmitted attribute", list)
	}
}

func TestGroupKeyMgmt_MatterAttributes(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	list := gkm.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}

func TestGroupKeyMgmt_MatterAcceptedCommands(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	list := gkm.MatterDescribe().AcceptedCommands
	if len(list) == 0 {
		t.Fatal("description AcceptedCommands is empty")
	}
}

func TestGroupKeyMgmt_MatterGeneratedCommands(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	list := gkm.MatterDescribe().GeneratedCommands
	if len(list) == 0 {
		t.Fatal("description GeneratedCommands is empty")
	}
}

// TestGKM_WriteGroupKeyMapRemovesDroppedBindings pins the replace
// semantics of Matter §11.2.6.1: writing the fabric-scoped
// GroupKeyMap list replaces it, so a binding the controller left out is
// unbound. Applying only the entries present leaves the dropped binding
// readable, and the next read then contradicts the write the bridge
// just acknowledged.
func TestGKM_WriteGroupKeyMapRemovesDroppedBindings(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})

	initial := []gkmdef.GroupKeyMapStruct{
		{GroupId: 100, GroupKeySetId: 1, FabricIndex: 2},
		{GroupId: 200, GroupKeySetId: 2, FabricIndex: 2},
	}
	if _, err := gkm.MatterWrite(ctx, 0x0000, initial); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap (initial): %v", err)
	}

	// Controller unbinds group 100 by writing a shortened list.
	shortened := []gkmdef.GroupKeyMapStruct{{GroupId: 200, GroupKeySetId: 2, FabricIndex: 2}}
	if _, err := gkm.MatterWrite(ctx, 0x0000, shortened); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap (shortened): %v", err)
	}

	v, ok := gkm.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0x0000)
	if !ok {
		t.Fatal("GroupKeyMap: ok=false after write")
	}
	got := v.([]gkmdef.GroupKeyMapStruct)
	if len(got) != 1 || got[0].GroupId != 200 {
		t.Fatalf("GroupKeyMap = %+v, want exactly the written binding for group 200", got)
	}

	// An empty write clears the whole fabric-scoped list.
	if _, err := gkm.MatterWrite(ctx, 0x0000, []gkmdef.GroupKeyMapStruct{}); err != nil {
		t.Fatalf("MatterWrite GroupKeyMap (empty): %v", err)
	}
	v, _ = gkm.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), 0x0000)
	if got := v.([]gkmdef.GroupKeyMapStruct); len(got) != 0 {
		t.Fatalf("GroupKeyMap after empty write = %+v, want empty", got)
	}
}

// TestGKM_StoredMappingToKeySet0_DroppedAtConstruction: a GroupKeyMap entry
// that maps a group to key set 0 — the fabric's IPK, outside the entry's
// "1 to 65535" (group-key-management.element.ts:109 at 2fc8945be) — that
// the store holds when the server is constructed is removed and logged:
// it is not served, and an appended entry is judged with the fabric's
// valid entries only. matter.js validates a behavior's state as it
// initialises (ServerBehaviorBacking.ts:64-67 at 2fc8945be), so it serves
// no such entry either.
func TestGKM_StoredMappingToKeySet0_DroppedAtConstruction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	fabric, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: 0x0A, NodeID: 0x0B, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []mstore.GroupKeyMapping{
		{FabricIndex: fabric, GroupID: 0x0102, GroupKeySetID: 0},
		{FabricIndex: fabric, GroupID: 0x0103, GroupKeySetID: 5},
	} {
		if err := fs.SetGroupKeyMapping(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	fctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
	v, _ := gkm.MatterRead(fctx, 0x0000)
	if got, want := v.([]gkmdef.GroupKeyMapStruct), []gkmdef.GroupKeyMapStruct{{GroupId: 0x0103, GroupKeySetId: 5, FabricIndex: fabric}}; !slices.Equal(got, want) {
		t.Errorf("GroupKeyMap %+v, want %+v (the mapping to key set 0 is not served)", got, want)
	}
	if !strings.Contains(logs.String(), "group_id=258") || !strings.Contains(logs.String(), "fabric_index="+strconv.Itoa(int(fabric))) {
		t.Errorf("no log line names the dropped mapping: %q", logs.String())
	}
	// An append: the dispatcher writes the fabric's entries as read plus
	// the new one.
	appended := append(v.([]gkmdef.GroupKeyMapStruct), gkmdef.GroupKeyMapStruct{GroupId: 0x0104, GroupKeySetId: 5})
	if _, err := gkm.MatterWrite(fctx, 0x0000, appended); err != nil {
		t.Fatalf("append after the restart: %v", err)
	}
	stored, _ := fs.ListGroupKeyMappings(ctx, fabric)
	if slices.ContainsFunc(stored, func(m mstore.GroupKeyMapping) bool { return m.GroupKeySetID == 0 }) {
		t.Errorf("the store still maps a group to key set 0: %+v", stored)
	}
}

// TestGKMCommandTable: the server runs exactly the commands it describes.
func TestGKMCommandTable(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	admin := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	for id := range datatype.CommandID(0x20) {
		_, err := gkm.MatterInvoke(admin, id, nil)
		if runs := !errors.Is(err, im.ErrUnsupportedCommand); runs != slices.Contains(gkm.MatterDescribe().AcceptedCommands, id) {
			t.Errorf("command 0x%02X: runs %t, described %t", id, runs, !runs)
		}
	}
}
