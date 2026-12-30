// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// errStoreDown stands in for a persistence layer that cannot answer.
// It carries a host's status in its chain: the server answers FAILURE all
// the same, and the host's status does not reach the wire.
var errStoreDown = fmt.Errorf("group store is unavailable: %w", contract.StatusError{Status: contract.StatusBusy, Message: "host store busy"})

// isStoreFailure reports whether err answers FAILURE and still reaches
// errStoreDown through errors.Is.
func isStoreFailure(err error) bool {
	return errors.Is(err, errStoreDown) && specserver.StatusOf(err) == contract.StatusFailure
}

// brokenGroupStore fails the one call each test names and answers every
// other call the way an empty store would. It exists because the
// GroupKeyManagement cluster is a facade over the store: the interesting
// paths are the ones where the store says no, and a working fake never
// reaches them.
type brokenGroupStore struct {
	failUpsert       bool
	failGet          bool
	failList         bool
	failRemoveSet    bool
	failSetMapping   bool
	failRemoveMap    bool
	failReplaceMap   bool
	failListMappings bool

	// mappings is the state a non-failing ListGroupKeyMappings returns.
	mappings []mstore.GroupKeyMapping
	// sets is the state a non-failing ListGroupKeySets returns.
	sets []mstore.GroupKeySet
}

func (*brokenGroupStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

func (*brokenGroupStore) ListGroupTable(context.Context, datatype.FabricIndex) ([]mstore.GroupTableEntry, error) {
	return nil, nil
}

func (s *brokenGroupStore) UpsertGroupKeySet(context.Context, mstore.GroupKeySet) error {
	if s.failUpsert {
		return errStoreDown
	}
	return nil
}

func (s *brokenGroupStore) GetGroupKeySet(_ context.Context, _ datatype.FabricIndex, id uint16) (mstore.GroupKeySet, error) {
	if s.failGet {
		return mstore.GroupKeySet{}, errStoreDown
	}
	for _, ks := range s.sets {
		if ks.GroupKeySetID == id {
			return ks, nil
		}
	}
	return mstore.GroupKeySet{}, mstore.ErrGroupKeySetNotFound
}

func (s *brokenGroupStore) ListGroupKeySets(context.Context, datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	if s.failList {
		return nil, errStoreDown
	}
	return s.sets, nil
}

func (s *brokenGroupStore) RemoveGroupKeySet(context.Context, datatype.FabricIndex, uint16) error {
	if s.failRemoveSet {
		return errStoreDown
	}
	return nil
}

func (s *brokenGroupStore) SetGroupKeyMapping(context.Context, mstore.GroupKeyMapping) error {
	if s.failSetMapping {
		return errStoreDown
	}
	return nil
}

func (s *brokenGroupStore) RemoveGroupKeyMapping(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	if s.failRemoveMap {
		return errStoreDown
	}
	return nil
}

func (s *brokenGroupStore) ReplaceGroupKeyMappings(context.Context, datatype.FabricIndex, []mstore.GroupKeyMapping) error {
	if s.failReplaceMap {
		return errStoreDown
	}
	return nil
}

func (s *brokenGroupStore) ListGroupKeyMappings(context.Context, datatype.FabricIndex) ([]mstore.GroupKeyMapping, error) {
	if s.failListMappings {
		return nil, errStoreDown
	}
	return s.mappings, nil
}

func newBrokenGKM(t *testing.T, s *brokenGroupStore) *core.GroupKeyManagement {
	t.Helper()
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: s})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	return gkm
}

// validKeySet is a KeySetWrite payload that passes every validation arm,
// so a test can vary exactly one field and know the refusal came from
// that field. EpochKey0 is 16 bytes (chip refuses another length,
// src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:302)
// and GroupKeySecurityPolicy is TrustFirst, the only policy matter.js
// GroupKeyManagementServer.ts:495-497 accepts.
func validKeySet(id uint16) gkmdef.KeySetWriteRequest {
	return keySetWrite(validCoreKeySet(id))
}

// validCoreKeySet is [validKeySet]'s key set in the module's struct, for a
// test that mutates it before it is sent.
func validCoreKeySet(id uint16) keySet {
	return keySet{
		GroupKeySetID:          id,
		GroupKeySecurityPolicy: uint8(mstore.SecurityPolicyTrustFirst),
		EpochKey0:              make([]byte, 16),
		EpochStartTime0:        1000,
	}
}

// TestGKMPrivilegesMatchTheElementAccessTags pins the privilege each
// command and each writable attribute demands. Every GroupKeyManagement
// command carries access "F A" — Administer — in matter.js
// packages/model/src/standard/elements/group-key-management.element.ts:58,64,75,81,
// and GroupKeyMap carries "RW F VM" — Manage — at :29. Getting one of
// these too low would let an Operate-privileged fabric rewrite another
// controller's group keys.
func TestGKMPrivilegesMatchTheElementAccessTags(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)

	const administer, manage, operate datatype.Privilege = 5, 4, 3
	for _, cmdID := range []uint32{0x00, 0x01, 0x03, 0x04} {
		if got := max(datatype.PrivilegeOperate, gkm.MatterDescribe().InvokePrivilege[datatype.CommandID(cmdID)]); got != administer {
			t.Errorf("MinInvokePrivilege(0x%02X) = %d, want %d (Administer, access \"F A\")", cmdID, got, administer)
		}
	}
	// A command the cluster does not carry falls back to the standard
	// default rather than accidentally advertising Administer.
	if got := max(datatype.PrivilegeOperate, gkm.MatterDescribe().InvokePrivilege[0x7F]); got != operate {
		t.Errorf("MinInvokePrivilege(unknown) = %d, want %d (Operate default)", got, operate)
	}

	if got := max(datatype.PrivilegeOperate, gkm.MatterDescribe().WritePrivilege[0x0000]); got != manage {
		t.Errorf("MinWritePrivilege(GroupKeyMap) = %d, want %d (Manage, access \"RW F VM\")", got, manage)
	}
	if got := max(datatype.PrivilegeOperate, gkm.MatterDescribe().WritePrivilege[0x0002]); got != operate {
		t.Errorf("MinWritePrivilege(MaxGroupsPerFabric) = %d, want %d (Operate default)", got, operate)
	}
}

// TestGKMUnsupportedCommandIsRefused covers the fall-through arm of the
// command dispatch. The cluster accepts exactly KeySetWrite 0x0,
// KeySetRead 0x1, KeySetRemove 0x3 and KeySetReadAllIndices 0x4
// (group-key-management.element.ts:58,64,75,81); anything else must
// answer UnsupportedCommand rather than succeed silently.
func TestGKMUnsupportedCommandIsRefused(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)

	// 0x02 is KeySetReadResponse — a response, never an accepted command.
	_, err := gkm.MatterInvoke(fabricCtx(1), 0x02, nil)
	var status im.StatusCodeError
	if !errors.As(err, &status) {
		t.Fatalf("err = %v (%T), want an im.StatusCodeError", err, err)
	}
	if got := status.MatterStatusCode(); got != contract.StatusUnsupportedCommand {
		t.Errorf("status = %v, want UnsupportedCommand", got)
	}
}

// TestGKMCommandsRejectTheWrongRequestType covers the payload type guard
// on each handler. The cluster is invoked with typed requests; a
// mismatched type is an invalid argument, not a request to act on
// whatever zero value the assertion would have produced — a
// zero-valued KeySetRemoveRequest would target key set 0, the IPK.
func TestGKMCommandsRejectTheWrongRequestType(t *testing.T) {
	t.Parallel()
	cases := map[string]uint32{
		"KeySetWrite":  0x00,
		"KeySetRead":   0x01,
		"KeySetRemove": 0x03,
	}
	for name, cmdID := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gkm := newGKM(t)
			_, err := gkm.MatterInvoke(fabricCtx(1), datatype.CommandID(cmdID), "not a request")
			var sce im.StatusCodeError
			if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidCommand {
				t.Fatalf("%s with a payload of the wrong type: %v, want INVALID_COMMAND", name, err)
			}
		})
	}
}

// TestGKMSurfacesStoreFailures pins that a persistence failure reaches
// the controller as an error. The cluster is a facade over the store, so
// a swallowed store error would answer Success on a key set that was
// never written — and a commissioner would then use a group key the
// bridge does not hold.
func TestGKMSurfacesStoreFailures(t *testing.T) {
	t.Parallel()
	ctx := fabricCtx(1)

	t.Run("KeySetWrite upsert fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failUpsert: true})
		if _, err := gkm.MatterInvoke(ctx, 0x00, validKeySet(7)); !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("KeySetWrite budget list fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failList: true})
		if _, err := gkm.MatterInvoke(ctx, 0x00, validKeySet(7)); !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("KeySetRead get fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failGet: true})
		_, err := gkm.MatterInvoke(ctx, 0x01, gkmdef.KeySetReadRequest{GroupKeySetId: 7})
		if !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
		// A store outage is not a NotFound: telling a controller the key
		// set does not exist would have it write a fresh one over a key
		// set that may still be there.
		var status im.StatusCodeError
		if errors.As(err, &status) && status.MatterStatusCode() == contract.StatusNotFound {
			t.Error("a store outage reported as NotFound")
		}
	})
	t.Run("KeySetRemove existence check fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failGet: true})
		if _, err := gkm.MatterInvoke(ctx, 0x03, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7}); !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("KeySetRemove delete fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{
			failRemoveSet: true,
			sets:          []mstore.GroupKeySet{{FabricIndex: 1, GroupKeySetID: 7}},
		})
		if _, err := gkm.MatterInvoke(ctx, 0x03, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7}); !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("KeySetReadAllIndices list fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failList: true})
		if _, err := gkm.MatterInvoke(ctx, 0x04, nil); !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("GroupKeyMap read fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failListMappings: true})
		if _, ok := gkm.MatterRead(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), 0x0000); ok {
			t.Fatal("GroupKeyMap answered ok=true while the store was down")
		}
	})
	t.Run("GroupKeyMap write list fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{failListMappings: true})
		_, err := gkm.MatterWrite(ctx, 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2}})
		if !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
	t.Run("GroupKeyMap write replace fails", func(t *testing.T) {
		t.Parallel()
		gkm := newBrokenGKM(t, &brokenGroupStore{
			failReplaceMap: true,
			mappings:       []mstore.GroupKeyMapping{{FabricIndex: 1, GroupID: 9, GroupKeySetID: 2}},
		})
		_, err := gkm.MatterWrite(ctx, 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2}})
		if !isStoreFailure(err) {
			t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
		}
	})
}

// midReplaceStore is a memstore whose key-map writes fail after the
// first one: a piecewise GroupKeyMap write
// (SetGroupKeyMapping per entry, RemoveGroupKeyMapping per dropped one)
// would land its sets and fail its removal, while the one atomic replace
// fails whole.
type midReplaceStore struct {
	*memstore.Store
}

func (midReplaceStore) RemoveGroupKeyMapping(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	return errStoreDown
}

func (midReplaceStore) ReplaceGroupKeyMappings(context.Context, datatype.FabricIndex, []mstore.GroupKeyMapping) error {
	return errStoreDown
}

// TestGKMGroupKeyMapWriteFailingMidReplaceKeepsTheOldMap: a store that
// refuses the GroupKeyMap write part-way leaves the map the fabric held,
// served under the same DataVersion, and the write fails (FAILURE) —
// the map is one store write (store.GroupKeys ReplaceGroupKeyMappings).
func TestGKMGroupKeyMapWriteFailingMidReplaceKeepsTheOldMap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mem := memstore.New()
	idx, err := mem.AddFabric(ctx, mstore.FabricRecord{FabricID: 1, NodeID: 2, RootPublicKey: []byte{4, 1}, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.SetGroupKeyMapping(ctx, mstore.GroupKeyMapping{FabricIndex: idx, GroupID: 9, GroupKeySetID: 2}); err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: midReplaceStore{mem}})
	if err != nil {
		t.Fatal(err)
	}
	before := gkm.MatterDataVersion()
	_, err = gkm.MatterWrite(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx}), 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2}})
	if !isStoreFailure(err) {
		t.Fatalf("err = %v (status %v), want FAILURE wrapping %v", err, specserver.StatusOf(err), errStoreDown)
	}
	got, err := mem.ListGroupKeyMappings(ctx, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].GroupID != 9 || got[0].GroupKeySetID != 2 {
		t.Errorf("stored GroupKeyMap after the refused write = %+v, want only group 9 -> set 2", got)
	}
	if after := gkm.MatterDataVersion(); after != before {
		t.Errorf("DataVersion %d -> %d after a refused write", before, after)
	}
}

// TestGKMGroupKeyMapWriteRejectsTheWrongValueType covers the type guard
// on the one writable attribute. GroupKeyMap is a list of
// GroupKeyMapStruct (group-key-management.element.ts:29-33); anything
// else must be refused rather than clearing the fabric's bindings, which
// is what an empty-list coercion would do.
func TestGKMGroupKeyMapWriteRejectsTheWrongValueType(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)
	_, err := gkm.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, "not a list")
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusInvalidDataType {
		t.Fatalf("GroupKeyMap write of a string: %v, want INVALID_DATA_TYPE", err)
	}
}

// TestGKMKeySetWriteEpochKeyLengthConstraint pins the 16-byte epoch-key
// constraint on all three slots: CONSTRAINT_ERROR. In matter.js the length
// is the request schema's, not the handler's — the model bounds each epoch
// key to 16 bytes (packages/model/src/standard/elements/group-key-management.element.ts:117-120,
// group-key-management.element.ts:122-125, group-key-management.element.ts:127-130 at 2fc8945be), TlvOfModel builds the bound into the request
// TLV (packages/types/src/tlv/TlvOfModel.ts:213-214, TlvOfModel.ts:320-326), and
// CommandInvokeResponse validates it before the handler
// (packages/protocol/src/action/server/CommandInvokeResponse.ts:492), a
// ValidationOutOfBoundsError answered CONSTRAINT_ERROR (TlvString.ts:92-100,
// ValidationError.ts:16-26); GroupKeyManagementServer.ts:431-522 has no
// length check. chip answers the same
// (src/app/clusters/group-key-mgmt-server/GroupKeyManagementCluster.cpp:300-305,
// GroupKeyManagementCluster.cpp:332-337, GroupKeyManagementCluster.cpp:371-376 at 043d5633). Storing a short key would leave the
// bridge deriving group session keys from material the controller never
// sent. Each subtest sets the accessing fabric, so the length check, not a
// missing fabric (UNSUPPORTED_ACCESS), is what refuses.
func TestGKMKeySetWriteEpochKeyLengthConstraint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("EpochKey0 too short", func(t *testing.T) {
		t.Parallel()
		gkm := newGKM(t)
		req := validKeySet(7)
		req.GroupKeySet.EpochKey0 = spec.Nullable[[]byte]{Value: make([]byte, 8)}
		if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, req); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("an 8-byte EpochKey0: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
		}
	})
	t.Run("EpochKey1 too long", func(t *testing.T) {
		t.Parallel()
		gkm := newGKM(t)
		req := validKeySet(7)
		req.GroupKeySet.EpochKey1 = spec.Nullable[[]byte]{Value: make([]byte, 17)}
		req.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: 2000}
		if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, req); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("a 17-byte EpochKey1: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
		}
	})
	t.Run("EpochKey2 too short", func(t *testing.T) {
		t.Parallel()
		gkm := newGKM(t)
		req := validKeySet(7)
		req.GroupKeySet.EpochKey1 = spec.Nullable[[]byte]{Value: make([]byte, 16)}
		req.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: 2000}
		req.GroupKeySet.EpochKey2 = spec.Nullable[[]byte]{Value: make([]byte, 4)}
		req.GroupKeySet.EpochStartTime2 = spec.Nullable[uint64]{Value: 3000}
		if _, err := gkm.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), 0x00, req); statusOf(err) != contract.StatusConstraintError {
			t.Fatalf("a 4-byte EpochKey2: %v (status %v), want CONSTRAINT_ERROR", err, statusOf(err))
		}
	})
}

// TestGKMKeySetWriteDisablesASlotOnTheSentinelStartTime pins the
// MAX_64BIT_TIME handling: an EpochStartTime of 0xFFFFFFFFFFFFFFFF
// disables its slot, the paired key nulled — before the checks, which read
// the disabled key set (see TestParityMatterJS_KeySetWriteDisablesBeforeTheChecks).
// Slot 1 carrying the sentinel with its key leaves a stored key set valid
// on slot 0 alone — not a refusal, and not a stored key with a nonsensical
// start time; slots 1 and 2 both carrying it are both absent, and the key
// set is accepted as well.
func TestGKMKeySetWriteDisablesASlotOnTheSentinelStartTime(t *testing.T) {
	t.Parallel()
	gkm := newGKM(t)

	req := validKeySet(7)
	req.GroupKeySet.EpochKey1 = spec.Nullable[[]byte]{Value: make([]byte, 16)}
	req.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: 0xFFFFFFFFFFFFFFFF}
	both := req
	both.GroupKeySet.GroupKeySetId = 8
	both.GroupKeySet.EpochKey2 = spec.Nullable[[]byte]{Value: make([]byte, 16)}
	both.GroupKeySet.EpochStartTime2 = spec.Nullable[uint64]{Value: 0xFFFFFFFFFFFFFFFF}
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, both); err != nil {
		t.Fatalf("KeySetWrite with slots 1 and 2 disabled: %v, want it accepted", err)
	}

	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, req); err != nil {
		t.Fatalf("KeySetWrite with slot 1 disabled: %v", err)
	}
	raw, err := gkm.MatterInvoke(fabricCtx(1), 0x01, gkmdef.KeySetReadRequest{GroupKeySetId: 7})
	if err != nil {
		t.Fatalf("KeySetRead: %v", err)
	}
	resp, ok := raw.(gkmdef.KeySetReadResponse)
	if !ok {
		t.Fatalf("KeySetRead returned %T, want KeySetReadResponse", raw)
	}
	if !resp.GroupKeySet.EpochStartTime1.Null || !resp.GroupKeySet.EpochStartTime2.Null {
		t.Errorf("EpochStartTime1/2 = %+v/%+v, want null for the disabled slots",
			resp.GroupKeySet.EpochStartTime1, resp.GroupKeySet.EpochStartTime2)
	}
	if resp.GroupKeySet.EpochStartTime0.Value != 1000 {
		t.Errorf("EpochStartTime0 = %+v, want the 1000 that was written", resp.GroupKeySet.EpochStartTime0)
	}
}

// TestGKMKeySetWriteEpochSlotOrdering pins the ordering rules matter.js
// GroupKeyManagementServer.ts:431-522 at 2fc8945be enforces between the three epoch
// slots, each answered INVALID_COMMAND by the handler: EpochStartTime1 not
// after EpochStartTime0 :469-474, EpochStartTime1 without EpochKey1
// :475-477, EpochKey2 without EpochKey1 :479-481, EpochStartTime2 not after
// EpochStartTime1 :482-490, EpochStartTime2 without EpochKey2 :491-493.
// Each case names one broken relationship; a bridge that accepted them
// would rotate onto a key at a time no controller agreed on.
func TestGKMKeySetWriteEpochSlotOrdering(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*keySet){
		"EpochStartTime1 not after EpochStartTime0": func(g *keySet) {
			g.EpochKey1 = make([]byte, 16)
			g.EpochStartTime1 = 1000 // equal to EpochStartTime0
		},
		"EpochStartTime1 set without EpochKey1": func(g *keySet) {
			g.EpochStartTime1 = 2000
		},
		"EpochKey2 without EpochKey1": func(g *keySet) {
			g.EpochKey2 = make([]byte, 16)
			g.EpochStartTime2 = 3000
		},
		"EpochStartTime2 not after EpochStartTime1": func(g *keySet) {
			g.EpochKey1 = make([]byte, 16)
			g.EpochStartTime1 = 2000
			g.EpochKey2 = make([]byte, 16)
			g.EpochStartTime2 = 2000
		},
		"EpochStartTime2 set without EpochKey2": func(g *keySet) {
			g.EpochKey1 = make([]byte, 16)
			g.EpochStartTime1 = 2000
			g.EpochStartTime2 = 3000
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gkm := newGKM(t)
			gks := validCoreKeySet(7)
			mutate(&gks)
			req := keySetWrite(gks)
			if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, req); statusOf(err) != contract.StatusInvalidCommand {
				t.Fatalf("KeySetWrite with %s: %v (status %v), want INVALID_COMMAND", name, err, statusOf(err))
			}
		})
	}
}
