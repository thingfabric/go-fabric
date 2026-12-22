// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright Project CHIP Authors, Apache-2.0.

// The datastore's rules as connectedhomeip states them at 043d5633,
// ported by meaning from src/app/server/tests/TestJointFabricDatastore.cpp
// at that commit; each test names its case.
package jointfabric

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

const (
	privView    = dsdef.DatastoreAccessControlEntryPrivilegeView
	privOperate = dsdef.DatastoreAccessControlEntryPrivilegeOperate
	privManage  = dsdef.DatastoreAccessControlEntryPrivilegeManage
	authCASE    = dsdef.DatastoreAccessControlEntryAuthModeCase
	authGroup   = dsdef.DatastoreAccessControlEntryAuthModeGroup
)

// keySetPush is one SyncNodeKeySet call.
type keySetPush struct {
	node  datatype.NodeID
	entry dsdef.DatastoreNodeKeySetEntryStruct
}

// keySetRecorder records the key set entries the datastore pushes.
type keySetRecorder struct {
	*trackingSync
	pmu    sync.Mutex
	pushes []keySetPush
}

func (r *keySetRecorder) SyncNodeKeySet(_ context.Context, n datatype.NodeID, e dsdef.DatastoreNodeKeySetEntryStruct) error {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.pushes = append(r.pushes, keySetPush{n, e})
	return nil
}

func u16(v uint16) spec.Nullable[uint16] { return spec.Nullable[uint16]{Value: v} }

// catGroup is a stored group 10 of CAT 0x2345 version 1 with Operate
// (SetUpCatGroup), beside node 123.
func catGroup(t *testing.T, port dsdef.DatastoreSync) *Datastore {
	t.Helper()
	d := newStore(t, port)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "node-a"))
	mustOK(t, d.AddGroup(t.Context(), dsdef.AddGroupRequest{GroupId: 10, FriendlyName: "cat-group", GroupKeySetId: nullU16(), GroupCat: u16(0x2345), GroupCatVersion: u16(1), GroupPermission: privOperate}))
	return d
}

// catUpdate is an UpdateGroup of group 10's CAT, version and permission.
func catUpdate(cat, version spec.Nullable[uint16], permission *dsdef.DatastoreAccessControlEntryPrivilegeEnum) dsdef.UpdateGroupRequest {
	req := dsdef.UpdateGroupRequest{GroupId: 10, FriendlyName: spec.Nullable[string]{Null: true}, GroupKeySetId: nullU16(), GroupCat: cat, GroupCatVersion: version}
	if permission == nil {
		req.GroupPermission.Null = true
	} else {
		req.GroupPermission.Value = *permission
	}
	return req
}

// TestUpdateGroupRejectsReservedCat is UpdateGroupRejectsReservedCatAndChangesNothing
// (:4078), UpdateGroupRejectsCatVersionZero (:4061) and
// UpdateGroupRejectsCatChangeKeepingStoredVersionZero (:4108): a refused
// CAT leaves the group as it was.
func TestUpdateGroupRejectsReservedCat(t *testing.T) {
	for _, c := range []struct {
		name          string
		cat, version  spec.Nullable[uint16]
		storedVersion uint16
	}{
		{"administrator CAT", u16(AdminCATIdentifier), u16(2), 1},
		{"anchor CAT", u16(AnchorCATIdentifier), u16(2), 1},
		{"CAT 0", u16(0), u16(2), 1},
		{"version 0", u16(0x3456), u16(0), 1},
		{"stored version 0", u16(0x3456), nullU16(), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := catGroup(t, newTrackingSync())
			d.t.Groups[0].GroupCatVersion = u16(c.storedVersion)
			before := d.GroupList()[0]
			if err := d.UpdateGroup(t.Context(), catUpdate(c.cat, c.version, new(privManage))); statusOf(err) != contract.StatusConstraintError {
				t.Errorf("UpdateGroup = %v, want CONSTRAINT_ERROR", err)
			}
			if got := d.GroupList()[0]; got != before {
				t.Errorf("group = %+v, want %+v", got, before)
			}
		})
	}
}

// TestUpdateGroupKeySetChangeSendsRemovalOfOldKeySet is the case of that
// name (:2269) with two members: every member of the group is sent the
// removal of the replaced key set, with the entry itself.
func TestUpdateGroupKeySetChangeSendsRemovalOfOldKeySet(t *testing.T) {
	port := &keySetRecorder{trackingSync: newTrackingSync()}
	d := newStore(t, port)
	ctx := t.Context()
	mustOK(t, d.AddGroup(ctx, dsdef.AddGroupRequest{GroupId: 10, FriendlyName: "g", GroupKeySetId: u16(5), GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: privView}))
	nodes := []datatype.NodeID{123, 124, 125}
	for _, n := range nodes {
		d.addEndpointEntry(ctx, 1, n, "e")
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, n, 1, 10))
	}
	port.pushes = nil
	req := catUpdate(nullU16(), nullU16(), nil)
	req.GroupKeySetId = u16(6)
	mustOK(t, d.UpdateGroup(ctx, req))
	for _, n := range nodes {
		if !slices.ContainsFunc(port.pushes, func(p keySetPush) bool {
			return p.node == n && p.entry.NodeId == n && p.entry.GroupKeySetId == 5 && p.entry.StatusEntry.State == stateDeletePending
		}) {
			t.Errorf("node %d was sent no removal of key set 5: %+v", n, port.pushes)
		}
	}
	for _, e := range d.NodeKeySetList() {
		if e.GroupKeySetId != 6 {
			t.Errorf("NodeKeySetList still holds %+v", e)
		}
	}
	if n := len(d.NodeKeySetList()); n != len(nodes) {
		t.Errorf("NodeKeySetList has %d entries, want %d", n, len(nodes))
	}
}
