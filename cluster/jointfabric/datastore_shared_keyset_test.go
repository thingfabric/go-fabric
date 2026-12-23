// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
)

// wantKeySet checks whether node 123 and its NodeKeySetList have key set id.
func wantKeySet(t *testing.T, step string, m *members, id uint16, want bool) {
	t.Helper()
	if _, listed := m.keySetState(123, id); listed != want || m.hasKeySet(123, id) != want {
		t.Errorf("%s: key set %d listed %v, on the node %v; want %v", step, id, listed, m.hasKeySet(123, id), want)
	}
}

// TestKeySetStaysForTheGroupsThatUseIt: a node loses a key set with the last
// of its memberships that uses it, by RemoveGroupIDFromEndpointForNode as by
// an UpdateGroup that replaces it; a membership being removed uses none.
func TestKeySetStaysForTheGroupsThatUseIt(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	groupWithKeySet(t, d, 5)
	mustOK(t, d.AddGroupKeySetEntry(ctx, keySet(6)))
	for _, g := range []datatype.GroupID{20, 21} {
		mustOK(t, d.AddGroup(ctx, dsdef.AddGroupRequest{GroupId: g, FriendlyName: "g", GroupKeySetId: u16(5), GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: privOperate}))
	}
	d.addEndpointEntry(ctx, 2, 123, "endpoint-b")
	add := func(ep datatype.EndpointNumber, g datatype.GroupID) {
		t.Helper()
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, ep, g))
	}
	remove := func(ep datatype.EndpointNumber, g datatype.GroupID) {
		t.Helper()
		mustOK(t, d.RemoveGroupIDFromEndpointForNode(ctx, 123, ep, g))
	}
	add(1, 10)
	add(2, 10)
	add(1, 20)
	remove(1, 10)
	wantKeySet(t, "group 10 still on endpoint 2", m, 5, true)
	remove(2, 10)
	wantKeySet(t, "group 20 still on the node", m, 5, true)

	add(1, 10)
	replace := catUpdate(nullU16(), nullU16(), nil)
	replace.GroupKeySetId = u16(6)
	mustOK(t, d.UpdateGroup(ctx, replace))
	wantKeySet(t, "group 10 moved to key set 6", m, 6, true)
	wantKeySet(t, "group 20 stays on key set 5", m, 5, true)

	m.refuseNext(callGroup, contract.StatusTimeout)
	if err := d.RemoveGroupIDFromEndpointForNode(ctx, 123, 1, 20); !errors.Is(err, ErrSync) {
		t.Fatalf("the refused removal: %v", err)
	}
	wantKeySet(t, "the last membership is being removed", m, 5, false)
	add(1, 21)
	wantKeySet(t, "another group brings it back", m, 5, true)
	remove(1, 21)
	wantKeySet(t, "only the membership being removed is left", m, 5, false)
}

// TestRefreshSendsAGroupAfterItsKeySet: a refresh writes the key set a node
// lacks before the membership that needs it, and keeps the membership Pending
// while the node refuses the key set. The node here refuses such a group with
// CONSTRAINT_ERROR, for which the next refresh would drop the membership.
func TestRefreshSendsAGroupAfterItsKeySet(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	groupWithKeySet(t, d, 11)
	m.needKeys = true
	m.refuseNext(callKeySet, contract.StatusTimeout)
	if err := d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10); !errors.Is(err, ErrSync) {
		t.Fatalf("AddGroupIDToEndpointForNode = %v, want ErrSync", err)
	}
	m.refuseNext(callKeys, contract.StatusTimeout)
	if err := d.RefreshNode(ctx, 123); !errors.Is(err, ErrSync) {
		t.Fatalf("RefreshNode without the key set = %v, want ErrSync", err)
	}
	if g := d.EndpointGroupIDList(); len(g) != 1 || g[0].StatusEntry.State != statePending {
		t.Fatalf("the membership without its key set: %+v", g)
	}
	mustOK(t, d.RefreshNode(ctx, 123))
	wantKeySet(t, "refreshed", m, 11, true)
	if g := d.EndpointGroupIDList(); len(g) != 1 || g[0].StatusEntry.State != stateCommitted {
		t.Errorf("the membership after the refresh: %+v", g)
	}
	if st := m.nodeState(123); st != stateCommitted {
		t.Errorf("the node is %v", st)
	}
}
