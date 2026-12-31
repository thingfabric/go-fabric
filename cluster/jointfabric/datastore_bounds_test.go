// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// listing is a node that lists n endpoints from first on, each with the
// given numbers of bindings and groups.
func (r *refreshSync) listing(first, n, bindings, groups int) {
	r.endpointsToFetch = nil
	r.bindings = map[uint16][]dsdef.DatastoreEndpointBindingEntryStruct{}
	r.groups = map[uint16][]dsdef.DatastoreGroupInformationEntryStruct{}
	for ep := first; ep < first+n; ep++ {
		r.endpointsToFetch = append(r.endpointsToFetch, dsdef.DatastoreEndpointEntryStruct{EndpointId: datatype.EndpointNumber(ep)})
		for i := range bindings {
			r.bindings[uint16(ep)] = append(r.bindings[uint16(ep)], dsdef.DatastoreEndpointBindingEntryStruct{
				EndpointId: datatype.EndpointNumber(ep), Binding: dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(i + 1))},
			})
		}
		for i := range groups {
			r.groups[uint16(ep)] = append(r.groups[uint16(ep)], dsdef.DatastoreGroupInformationEntryStruct{GroupId: uint64(i + 1)})
		}
	}
}

// TestRefreshForgetsUnlistedEndpoints: what a node had on endpoints it no
// longer lists leaves with them, so a node with other endpoints at each
// refresh has the entries of its last list.
func TestRefreshForgetsUnlistedEndpoints(t *testing.T) {
	ctx := t.Context()
	r := &refreshSync{trackingSync: newTrackingSync()}
	d := newStore(t, r)
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	for round := range 4 {
		r.listing(1+10*round, 10, 16, 3)
		mustOK(t, d.RefreshNode(ctx, 5))
		if b, g, e := len(d.EndpointBindingList()), len(d.EndpointGroupIDList()), len(d.NodeEndpointList()); b != 160 || g != 30 || e != 10 {
			t.Fatalf("after refresh %d: %d bindings, %d memberships, %d endpoints", round+1, b, g, e)
		}
	}
}

// TestNodeEntriesAreBounded: a node that lists more bindings or memberships,
// all endpoints together, than a node may have ends the refresh with
// ErrNoMemory and changes neither list; a node at its bounds leaves the
// places of the others alone.
func TestNodeEntriesAreBounded(t *testing.T) {
	ctx := t.Context()
	r := &refreshSync{trackingSync: newTrackingSync()}
	d := newStore(t, r)
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	mustOK(t, d.AddPendingNode(ctx, 6, "other"))
	r.listing(1, 13, 15, 0)
	if err := d.RefreshNode(ctx, 5); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("refresh of a node with %d bindings: %v", 13*15, err)
	}
	r.listing(1, 129, 0, 2)
	if err := d.RefreshNode(ctx, 5); !errors.Is(err, ErrNoMemory) {
		t.Fatalf("refresh of a node with %d memberships: %v", 129*2, err)
	}
	if b, g := len(d.EndpointBindingList()), len(d.EndpointGroupIDList()); b != 0 || g != 0 {
		t.Fatalf("the refused refreshes left %d bindings, %d memberships", b, g)
	}

	r.listing(1, 16, maxBindingsPerNode/16, maxMembershipsPerNode/16)
	for i := range MaxACLs {
		v := viewCASE
		v.Subjects = spec.ValueOf([]uint64{uint64(i) + 1})
		r.acls = append(r.acls, dsdef.DatastoreACLEntryStruct{AclEntry: v})
	}
	mustOK(t, d.RefreshNode(ctx, 5))
	if b, g, a := len(d.EndpointBindingList()), len(d.EndpointGroupIDList()), len(d.NodeACLList()); b != maxBindingsPerNode || g != maxMembershipsPerNode || a != MaxACLs {
		t.Fatalf("at the bounds: %d bindings, %d memberships, %d ACL entries", b, g, a)
	}
	target := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](0x100)}
	mustOK(t, d.AddGroup(ctx, addGroup(0x100, nullU16())))
	d.addEndpointEntry(ctx, 1, 6, "e")
	if err := d.AddBindingToEndpointForNode(ctx, 5, 1, target); !errors.Is(err, ErrNoMemory) {
		t.Errorf("a further binding of the full node: %v", err)
	}
	if err := d.AddGroupIDToEndpointForNode(ctx, 5, 1, 0x100); !errors.Is(err, ErrNoMemory) {
		t.Errorf("a further membership of the full node: %v", err)
	}
	if err := d.AddACLToNode(ctx, 5, viewCASE); !errors.Is(err, ErrNoMemory) {
		t.Errorf("a further ACL entry of the full node: %v", err)
	}
	r.acls = nil
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 6, 1, target))
	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 6, 1, 0x100))
	mustOK(t, d.AddACLToNode(ctx, 6, viewCASE))
}

// TestEveryListIDHeld: a new entry while every list id is held is refused
// and changes nothing.
func TestEveryListIDHeld(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, newTrackingSync())
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	d.addEndpointEntry(ctx, 1, 5, "e")
	d.mu.Lock()
	for id := range 1 << 16 {
		var e bindingEntry
		e.NodeId, e.EndpointId, e.ListId = datatype.NodeID(100+id/100), 1, uint16(id)
		d.t.Bindings = append(d.t.Bindings, e)
	}
	d.mu.Unlock()
	target := dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](1)}
	if err := d.AddBindingToEndpointForNode(ctx, 5, 1, target); !errors.Is(err, ErrNoMemory) {
		t.Errorf("a binding without a free list id: %v", err)
	}
	if err := d.AddACLToNode(ctx, 5, viewCASE); !errors.Is(err, ErrNoMemory) {
		t.Errorf("an ACL entry without a free list id: %v", err)
	}
	d.mu.Lock()
	err := d.mergeBindingsLocked(5, []fetchedList[dsdef.DatastoreEndpointBindingEntryStruct]{{1, []dsdef.DatastoreEndpointBindingEntryStruct{{EndpointId: 1, Binding: target}}}})
	d.mu.Unlock()
	if !errors.Is(err, ErrNoMemory) {
		t.Errorf("a fetched binding without a free list id: %v", err)
	}
	if b, a := len(d.EndpointBindingList()), len(d.NodeACLList()); b != 1<<16 || a != 0 {
		t.Errorf("%d bindings, %d ACL entries", b, a)
	}
}

// keySetWrites counts the writes of a key set by node.
type keySetWrites struct {
	*trackingSync
	nodes map[datatype.NodeID]int
}

func (k *keySetWrites) SyncNodeKeySet(_ context.Context, node datatype.NodeID, _ dsdef.DatastoreNodeKeySetEntryStruct) error {
	k.nodes[node]++
	return nil
}

// TestRemovedNodeLeavesWithItsEntries: a node that is removed leaves nothing
// behind, and a key set changed later goes to the remaining nodes alone.
func TestRemovedNodeLeavesWithItsEntries(t *testing.T) {
	ctx := t.Context()
	k := &keySetWrites{newTrackingSync(), map[datatype.NodeID]int{}}
	d := newStore(t, k)
	ks := dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 7, EpochKey0: spec.ValueOf(make([]byte, epochKeySize)), EpochKey1: spec.Nullable[[]byte]{Null: true}, EpochKey2: spec.Nullable[[]byte]{Null: true}}
	mustOK(t, d.AddGroupKeySetEntry(ctx, ks))
	g := addGroup(0x10, nullU16())
	g.GroupKeySetId = spec.ValueOf[uint16](7)
	mustOK(t, d.AddGroup(ctx, g))
	for _, n := range []datatype.NodeID{5, 6} {
		mustOK(t, d.AddPendingNode(ctx, n, "n"))
		d.addEndpointEntry(ctx, 1, n, "e")
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, n, 1, 0x10))
		mustOK(t, d.AddBindingToEndpointForNode(ctx, n, 1, dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](1)}))
		mustOK(t, d.AddACLToNode(ctx, n, viewCASE))
	}
	mustOK(t, d.RemoveNode(ctx, 5))
	clear(k.nodes)
	mustOK(t, d.UpdateGroupKeySetEntry(ctx, ks))
	if k.nodes[5] != 0 || k.nodes[6] != 1 {
		t.Errorf("the changed key set went to %v", k.nodes)
	}
	if e, g, b, ks, a := d.NodeEndpointList(), d.EndpointGroupIDList(), d.EndpointBindingList(), d.NodeKeySetList(), d.NodeACLList(); len(e) != 1 || len(g) != 1 || len(b) != 1 || len(ks) != 1 || len(a) != 1 {
		t.Errorf("after the removal: endpoints %+v, memberships %+v, bindings %+v, key sets %+v, ACL %+v", e, g, b, ks, a)
	}
}

// removingSync removes the node from the datastore while its refresh fetches
// the ACL.
type removingSync struct {
	*refreshSync
	d *Datastore
}

func (r *removingSync) FetchACLList(ctx context.Context, node datatype.NodeID) ([]dsdef.DatastoreACLEntryStruct, error) {
	if err := r.d.RemoveNode(ctx, node); err != nil {
		return nil, err
	}
	return r.refreshSync.FetchACLList(ctx, node)
}

// TestRefreshOfARemovedNodeAddsNothing: a node removed while its refresh runs
// ends the refresh, and nothing of it comes back.
func TestRefreshOfARemovedNodeAddsNothing(t *testing.T) {
	ctx := t.Context()
	r := &removingSync{refreshSync: &refreshSync{trackingSync: newTrackingSync()}}
	r.listing(1, 1, 1, 1)
	r.acls = []dsdef.DatastoreACLEntryStruct{{AclEntry: viewCASE}}
	d := newStore(t, r)
	r.d = d
	mustOK(t, d.AddPendingNode(ctx, 5, "n"))
	if err := d.RefreshNode(ctx, 5); !errors.Is(err, ErrNotFound) {
		t.Errorf("RefreshNode = %v, want ErrNotFound", err)
	}
	if b, a := len(d.EndpointBindingList()), len(d.NodeACLList()); b != 0 || a != 0 || r.syncedACLs != nil {
		t.Errorf("%d bindings, %d ACL entries, wrote %+v", b, a, r.syncedACLs)
	}
}

// TestLoadedTablesShrink: a stored record beyond the bounds loads, holds what
// a node may have, and the next change stores it so.
func TestLoadedTablesShrink(t *testing.T) {
	ctx := t.Context()
	var big tables
	big.Nodes = []dsdef.DatastoreNodeInformationEntryStruct{{NodeId: 5}}
	big.Endpoints = []dsdef.DatastoreEndpointEntryStruct{{NodeId: 5, EndpointId: 1}, {NodeId: 9, EndpointId: 1}}
	for i := range 3000 {
		var b bindingEntry
		b.NodeId, b.EndpointId, b.ListId = 5, datatype.EndpointNumber(i%3), uint16(i)
		big.Bindings = append(big.Bindings, b)
		var g groupEntry
		g.NodeId, g.EndpointId, g.GroupId = 5, datatype.EndpointNumber(i%3), datatype.GroupID(i+1)
		big.EndpointGroupIDs = append(big.EndpointGroupIDs, g)
	}
	for _, n := range []datatype.NodeID{5, 9, 0xA} { // 9 was removed, 0xA was only forced in
		var k nodeKeySetEntry
		k.NodeId, k.GroupKeySetId = n, 7
		big.NodeKeySets = append(big.NodeKeySets, k)
	}
	raw, err := json.Marshal(big)
	mustOK(t, err)
	key := store.SecretSetting(settingPrefix + "k")
	st := &memStore{m: map[string]string{key.Name(): string(raw)}}
	open := func() *Datastore {
		d, err := NewDatastore(ctx, DatastoreConfig{Version: versiontest.Profile(), Sync: newTrackingSync(), Store: st, Key: "k"})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	want := func(d *Datastore) {
		t.Helper()
		if b, g := len(d.EndpointBindingList()), len(d.EndpointGroupIDList()); b != maxBindingsPerNode || g != maxMembershipsPerNode {
			t.Errorf("%d bindings, %d memberships", b, g)
		}
		for _, b := range d.EndpointBindingList() {
			if b.EndpointId == 2 {
				t.Fatalf("a binding of an endpoint the node does not list: %+v", b)
			}
		}
		if ks := d.NodeKeySetList(); len(ks) != 2 || ks[0].NodeId != 5 || ks[1].NodeId != 0xA {
			t.Errorf("key set entries %+v", ks)
		}
	}
	d := open()
	want(d)
	mustOK(t, d.UpdateNode(ctx, 5, "renamed"))
	if n := len(st.m[key.Name()]); n >= len(raw)/2 {
		t.Errorf("the record has %d bytes, it had %d", n, len(raw))
	}
	want(open())
}
