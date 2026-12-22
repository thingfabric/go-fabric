// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright Project CHIP Authors, Apache-2.0.

// JointFabricDatastore: a port of connectedhomeip
// src/app/server/tests/TestJointFabricDatastore.cpp at 6170af84 (26
// TEST), by meaning. chip's JointFabricDatastore is the Datastore's host
// methods; its TrackingDelegate (:45-198) is trackingSync, which answers
// each push at once and records the last one of each kind; its
// DummyListener (:36-43) is a NodeList change subscription. The span
// ownership cases (:256, :283, :325) hold here as "the datastore keeps
// its own copy of what it was given". The deferred-completion cases
// (:676-876) run the push in a goroutine whose port call blocks until the
// test releases it, while other operations run.
package jointfabric

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// trackingSync is TrackingDelegate (:45-198).
type trackingSync struct {
	mu                    sync.Mutex
	endpointsToFetch      []dsdef.DatastoreEndpointEntryStruct
	fetchedGroupKeySetIDs []uint16
	epochKey0, epochKey1  []byte

	fetchEndpointListCalls, fetchGroupKeySetListCalls, fetchGroupKeySetCalls, fetchACLListCalls int

	lastEndpointGroup *dsdef.DatastoreEndpointGroupIDEntryStruct
	lastNodeKeySet    *dsdef.DatastoreNodeKeySetEntryStruct
	lastACL           *dsdef.DatastoreACLEntryStruct
	// lastBindingWrite is the last SyncEndpointBindings call.
	lastBindingWrite *bindingWrite

	// defer* make the next push of the kind wait until released.
	deferBinding, deferACL bool
	deferred               chan struct{} // closed by release
	waiting                chan struct{} // closed when the deferred push waits
}

func newTrackingSync() *trackingSync {
	return &trackingSync{epochKey0: []byte{0x10, 0x11, 0x12}, epochKey1: []byte{0x20, 0x21}}
}

// deferNext arms the deferral of the next binding or ACL push.
func (s *trackingSync) deferNext(binding bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deferBinding, s.deferACL = binding, !binding
	s.deferred, s.waiting = make(chan struct{}), make(chan struct{})
}

func (s *trackingSync) wait(kind *bool) {
	s.mu.Lock()
	if !*kind {
		s.mu.Unlock()
		return
	}
	*kind = false
	deferred, waiting := s.deferred, s.waiting
	s.mu.Unlock()
	close(waiting)
	<-deferred
}

func (s *trackingSync) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastEndpointGroup, s.lastNodeKeySet, s.lastBindingWrite, s.lastACL = nil, nil, nil, nil
}

func (s *trackingSync) SyncEndpointGroupID(_ context.Context, _ datatype.NodeID, e dsdef.DatastoreEndpointGroupIDEntryStruct) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastEndpointGroup = &e
	return nil
}

func (s *trackingSync) SyncNodeKeySet(_ context.Context, _ datatype.NodeID, e dsdef.DatastoreNodeKeySetEntryStruct) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastNodeKeySet = &e
	return nil
}

// bindingWrite is one SyncEndpointBindings call.
type bindingWrite struct {
	nodeID   datatype.NodeID
	endpoint datatype.EndpointNumber
	entries  []dsdef.DatastoreEndpointBindingEntryStruct
}

func (s *trackingSync) SyncEndpointBindings(_ context.Context, nodeID datatype.NodeID, ep datatype.EndpointNumber, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	s.wait(&s.deferBinding)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastBindingWrite = &bindingWrite{nodeID: nodeID, endpoint: ep, entries: slices.Clone(entries)}
	return nil
}

func (*trackingSync) SyncBindings(context.Context, datatype.NodeID, []dsdef.DatastoreEndpointBindingEntryStruct) error {
	return nil
}

func (s *trackingSync) SyncACL(_ context.Context, _ datatype.NodeID, e dsdef.DatastoreACLEntryStruct) error {
	s.wait(&s.deferACL)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastACL = &e
	return nil
}

func (*trackingSync) SyncACLs(context.Context, datatype.NodeID, []dsdef.DatastoreACLEntryStruct) error {
	return nil
}

func (*trackingSync) SyncGroupKeySet(context.Context, datatype.NodeID, dsdef.DatastoreGroupKeySetStruct) error {
	return nil
}

func (*trackingSync) FetchEndpointBindingList(context.Context, datatype.NodeID, datatype.EndpointNumber) ([]dsdef.DatastoreEndpointBindingEntryStruct, error) {
	return nil, nil
}

func (s *trackingSync) FetchEndpointList(context.Context, datatype.NodeID) ([]dsdef.DatastoreEndpointEntryStruct, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchEndpointListCalls++
	return s.endpointsToFetch, nil
}

func (*trackingSync) FetchEndpointGroupList(context.Context, datatype.NodeID, datatype.EndpointNumber) ([]dsdef.DatastoreGroupInformationEntryStruct, error) {
	return nil, nil
}

func (s *trackingSync) FetchGroupKeySetList(context.Context, datatype.NodeID) ([]uint16, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchGroupKeySetListCalls++
	return s.fetchedGroupKeySetIDs, nil
}

func (s *trackingSync) FetchGroupKeySet(_ context.Context, _ datatype.NodeID, id uint16) (dsdef.DatastoreGroupKeySetStruct, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchGroupKeySetCalls++
	return dsdef.DatastoreGroupKeySetStruct{
		GroupKeySetId: id,
		EpochKey0:     spec.Nullable[[]byte]{Value: s.epochKey0},
		EpochKey1:     spec.Nullable[[]byte]{Value: s.epochKey1},
		EpochKey2:     spec.Nullable[[]byte]{Null: true},
	}, nil
}

func (s *trackingSync) FetchACLList(context.Context, datatype.NodeID) ([]dsdef.DatastoreACLEntryStruct, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetchACLListCalls++
	return nil, nil
}

func newStore(t *testing.T, port dsdef.DatastoreSync) *Datastore {
	t.Helper()
	d, err := NewDatastore(t.Context(), DatastoreConfig{Sync: port})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// nodeListChanges counts NodeList change reports — DummyListener (:36-43).
func nodeListChanges(d *Datastore) (count func() int, unsubscribe func()) {
	var mu sync.Mutex
	n := 0
	unsub := d.OnAttributeChange(func(_ context.Context, c contract.Change) {
		if slices.Contains(c.Attributes, dsdef.AttrNodeList) {
			mu.Lock()
			n++
			mu.Unlock()
		}
	})
	return func() int { mu.Lock(); defer mu.Unlock(); return n }, unsub
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestAddPendingNodeNotifiesListener is :200-210.
func TestAddPendingNodeNotifiesListener(t *testing.T) {
	d := newStore(t, nil)
	count, unsub := nodeListChanges(d)
	defer unsub()
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	if count() == 0 {
		t.Fatal("NodeList change not reported")
	}
}

// TestRemoveListenerPreventsNotification is :212-224.
func TestRemoveListenerPreventsNotification(t *testing.T) {
	d := newStore(t, nil)
	count, unsub := nodeListChanges(d)
	unsub()
	mustOK(t, d.AddPendingNode(t.Context(), 456, "controller-b"))
	if count() != 0 {
		t.Fatal("an unsubscribed listener heard the change")
	}
}

// TestRefreshNonExistentNodeFails is :226-235.
func TestRefreshNonExistentNodeFails(t *testing.T) {
	d := newStore(t, newTrackingSync())
	if err := d.RefreshNode(t.Context(), 999); err == nil {
		t.Fatal("refresh of an unknown node succeeded")
	}
}

// TestUpdateNodeChangesFriendlyNameAndNotifiesListener is :237-254.
func TestUpdateNodeChangesFriendlyNameAndNotifiesListener(t *testing.T) {
	d := newStore(t, newTrackingSync())
	mustOK(t, d.AddPendingNode(t.Context(), 123, "original-name"))
	count, unsub := nodeListChanges(d)
	defer unsub()
	mustOK(t, d.UpdateNode(t.Context(), 123, "updated-name"))
	if count() == 0 {
		t.Fatal("NodeList change not reported")
	}
	if nodes := d.NodeList(); len(nodes) != 1 || nodes[0].FriendlyName != "updated-name" {
		t.Fatalf("NodeList = %+v", nodes)
	}
}

// TestAddGroupKeySetEntryOwnsSpanData is :256-281: the stored key set is
// the datastore's copy.
func TestAddGroupKeySetEntryOwnsSpanData(t *testing.T) {
	d := newStore(t, nil)
	k0, k1 := []byte{0x01, 0x02, 0x03}, []byte{0x11, 0x12}
	mustOK(t, d.AddGroupKeySetEntry(t.Context(), dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 11, EpochKey0: spec.Nullable[[]byte]{Value: k0}, EpochKey1: spec.Nullable[[]byte]{Value: k1}, EpochKey2: spec.Nullable[[]byte]{Null: true}}))
	k0[0], k1[1] = 0xEE, 0xFF
	list := d.GroupKeySetList()
	if len(list) != 1 {
		t.Fatalf("GroupKeySetList = %+v", list)
	}
	if s := list[0]; string(s.EpochKey0.Value) != "\x01\x02\x03" || string(s.EpochKey1.Value) != "\x11\x12" || !s.EpochKey2.Null {
		t.Fatalf("stored key set %+v", s)
	}
}

// TestAddAndUpdateAdminOwnsFriendlyNameAndIcac is :283-323.
func TestAddAndUpdateAdminOwnsFriendlyNameAndIcac(t *testing.T) {
	d := newStore(t, newTrackingSync())
	icac := []byte{0x01, 0x02, 0x03}
	mustOK(t, d.AddAdmin(t.Context(), dsdef.DatastoreAdministratorInformationEntryStruct{NodeId: 100, VendorId: 55, FriendlyName: "admin-one", Icac: icac}))
	icac[0] = 0xAA
	if a := d.AdminList(); len(a) != 1 || a[0].FriendlyName != "admin-one" || string(a[0].Icac) != "\x01\x02\x03" {
		t.Fatalf("AdminList = %+v", a)
	}
	name, icac2 := "admin-two", []byte{0x0A, 0x0B}
	mustOK(t, d.UpdateAdmin(t.Context(), 100, &name, &icac2))
	icac2[0] = 0xCC
	if a := d.AdminList(); a[0].FriendlyName != "admin-two" || string(a[0].Icac) != "\x0A\x0B" {
		t.Fatalf("AdminList = %+v", a)
	}
}

// TestAddGroupAndUpdateEndpointOwnBufferBackedFriendlyNames is :325-357.
func TestAddGroupAndUpdateEndpointOwnBufferBackedFriendlyNames(t *testing.T) {
	d := newStore(t, newTrackingSync())
	mustOK(t, d.AddGroup(t.Context(), dsdef.AddGroupRequest{GroupId: 10, FriendlyName: "living-room", GroupKeySetId: spec.Nullable[uint16]{Value: 99}, GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: dsdef.DatastoreAccessControlEntryPrivilegeView}))
	if g := d.GroupList(); len(g) != 1 || g[0].FriendlyName != "living-room" {
		t.Fatalf("GroupList = %+v", g)
	}
	d.addEndpointEntry(t.Context(), 2, 123, "switch-1")
	if e := d.NodeEndpointList(); len(e) != 1 || e[0].FriendlyName != "switch-1" {
		t.Fatalf("NodeEndpointList = %+v", e)
	}
	mustOK(t, d.UpdateEndpointForNode(t.Context(), 123, 2, "switch-main"))
	if e := d.NodeEndpointList(); e[0].FriendlyName != "switch-main" {
		t.Fatalf("NodeEndpointList = %+v", e)
	}
}

func nullU16() spec.Nullable[uint16] { return spec.Nullable[uint16]{Null: true} }

// updateGroupWithNull is :370-443: a field AddGroup stored null takes the
// UpdateGroup's value.
func updateGroupWithNull(t *testing.T, add dsdef.AddGroupRequest, upd dsdef.UpdateGroupRequest, check func(dsdef.DatastoreGroupInformationEntryStruct) bool) {
	t.Helper()
	d := newStore(t, newTrackingSync())
	mustOK(t, d.AddGroup(t.Context(), add))
	upd.GroupId, upd.FriendlyName, upd.GroupPermission = add.GroupId, spec.Nullable[string]{Null: true}, spec.Nullable[dsdef.DatastoreAccessControlEntryPrivilegeEnum]{Null: true}
	mustOK(t, d.UpdateGroup(t.Context(), upd))
	if g := d.GroupList(); len(g) != 1 || !check(g[0]) {
		t.Fatalf("GroupList = %+v", g)
	}
}

// TestUpdateGroupWithNullStoredGroupKeySetIDSucceeds is :370-393.
func TestUpdateGroupWithNullStoredGroupKeySetIDSucceeds(t *testing.T) {
	updateGroupWithNull(t,
		dsdef.AddGroupRequest{GroupId: 10, FriendlyName: "group-a", GroupKeySetId: nullU16(), GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: dsdef.DatastoreAccessControlEntryPrivilegeView},
		dsdef.UpdateGroupRequest{GroupKeySetId: spec.Nullable[uint16]{Value: 5}, GroupCat: nullU16(), GroupCatVersion: nullU16()},
		func(g dsdef.DatastoreGroupInformationEntryStruct) bool {
			return !g.GroupKeySetId.Null && g.GroupKeySetId.Value == 5
		})
}

// TestUpdateGroupWithNullStoredGroupCATSucceeds is :395-418.
func TestUpdateGroupWithNullStoredGroupCATSucceeds(t *testing.T) {
	updateGroupWithNull(t,
		dsdef.AddGroupRequest{GroupId: 11, FriendlyName: "group-b", GroupKeySetId: nullU16(), GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: dsdef.DatastoreAccessControlEntryPrivilegeView},
		dsdef.UpdateGroupRequest{GroupKeySetId: nullU16(), GroupCat: spec.Nullable[uint16]{Value: 0x1234}, GroupCatVersion: nullU16()},
		func(g dsdef.DatastoreGroupInformationEntryStruct) bool {
			return !g.GroupCat.Null && g.GroupCat.Value == 0x1234
		})
}

// TestUpdateGroupWithNullStoredGroupCATVersionSucceeds is :420-443.
func TestUpdateGroupWithNullStoredGroupCATVersionSucceeds(t *testing.T) {
	updateGroupWithNull(t,
		dsdef.AddGroupRequest{GroupId: 12, FriendlyName: "group-c", GroupKeySetId: nullU16(), GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: dsdef.DatastoreAccessControlEntryPrivilegeView},
		dsdef.UpdateGroupRequest{GroupKeySetId: nullU16(), GroupCat: nullU16(), GroupCatVersion: spec.Nullable[uint16]{Value: 7}},
		func(g dsdef.DatastoreGroupInformationEntryStruct) bool {
			return !g.GroupCatVersion.Null && g.GroupCatVersion.Value == 7
		})
}

// TestRefreshNodeFetchesGroupKeySetsAndCommitsNode is :445-476, with the
// key set the node reports not adopted: chip's case expects key set 77 in
// GroupKeySetList, which owner decision 129 refuses (R2-P6-sec-1106,
// ahead of chip).
func TestRefreshNodeFetchesGroupKeySetsAndCommitsNode(t *testing.T) {
	s := newTrackingSync()
	s.fetchedGroupKeySetIDs = []uint16{77}
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	mustOK(t, d.RefreshNode(t.Context(), 123))
	if s.fetchEndpointListCalls != 1 || s.fetchGroupKeySetListCalls != 1 || s.fetchGroupKeySetCalls != 1 || s.fetchACLListCalls != 1 {
		t.Fatalf("fetches %d %d %d %d", s.fetchEndpointListCalls, s.fetchGroupKeySetListCalls, s.fetchGroupKeySetCalls, s.fetchACLListCalls)
	}
	if list := d.GroupKeySetList(); len(list) != 0 {
		t.Fatalf("GroupKeySetList = %+v, the node's key set adopted", list)
	}
	if n := d.NodeList(); len(n) != 1 || n[0].CommissioningStatusEntry.State != stateCommitted {
		t.Fatalf("NodeList = %+v", n)
	}
}

// groupOnEndpoint is the setup of :478-583: node 123, endpoint 1, group 10
// with key set 55.
func groupOnEndpoint(t *testing.T) (*Datastore, *trackingSync) {
	t.Helper()
	s := newTrackingSync()
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	d.addEndpointEntry(t.Context(), 1, 123, "endpoint-a")
	mustOK(t, d.AddGroup(t.Context(), dsdef.AddGroupRequest{GroupId: 10, FriendlyName: "group-a", GroupKeySetId: spec.Nullable[uint16]{Value: 55}, GroupCat: nullU16(), GroupCatVersion: nullU16(), GroupPermission: dsdef.DatastoreAccessControlEntryPrivilegeView}))
	mustOK(t, d.AddGroupIDToEndpointForNode(t.Context(), 123, 1, 10))
	return d, s
}

// TestAddGroupIDToEndpointForNodeAddsMissingNodeKeySet is :478-514.
func TestAddGroupIDToEndpointForNodeAddsMissingNodeKeySet(t *testing.T) {
	d, s := groupOnEndpoint(t)
	if len(d.EndpointGroupIDList()) != 1 {
		t.Fatalf("EndpointGroupIDList = %+v", d.EndpointGroupIDList())
	}
	nks := d.NodeKeySetList()
	if len(nks) != 1 || nks[0].NodeId != 123 || nks[0].GroupKeySetId != 55 || nks[0].StatusEntry.State != statePending {
		t.Fatalf("NodeKeySetList = %+v", nks)
	}
	if e := s.lastNodeKeySet; e == nil || e.NodeId != 123 || e.GroupKeySetId != 55 || e.StatusEntry.State != statePending {
		t.Fatalf("last node key set push %+v", e)
	}
	if e := s.lastEndpointGroup; e == nil || e.NodeId != 123 || e.EndpointId != 1 || e.GroupId != 10 || e.StatusEntry.State != statePending {
		t.Fatalf("last endpoint group push %+v", e)
	}
}

// TestAddGroupIDToEndpointForNodeIsIdempotentForDuplicateAssignments is
// :516-544.
func TestAddGroupIDToEndpointForNodeIsIdempotentForDuplicateAssignments(t *testing.T) {
	d, s := groupOnEndpoint(t)
	s.reset()
	mustOK(t, d.AddGroupIDToEndpointForNode(t.Context(), 123, 1, 10))
	if len(d.EndpointGroupIDList()) != 1 || len(d.NodeKeySetList()) != 1 || s.lastEndpointGroup != nil || s.lastNodeKeySet != nil {
		t.Fatalf("a duplicate assignment changed or pushed: %+v %+v", d.EndpointGroupIDList(), d.NodeKeySetList())
	}
}

// TestRemoveGroupIdFromEndpointSyncsDeletePendingEntries is :546-583.
func TestRemoveGroupIdFromEndpointSyncsDeletePendingEntries(t *testing.T) {
	d, s := groupOnEndpoint(t)
	s.reset()
	mustOK(t, d.RemoveGroupIDFromEndpointForNode(t.Context(), 123, 1, 10))
	if e := s.lastEndpointGroup; e == nil || e.NodeId != 123 || e.EndpointId != 1 || e.GroupId != 10 || e.StatusEntry.State != stateDeletePending {
		t.Fatalf("last endpoint group push %+v", e)
	}
	if e := s.lastNodeKeySet; e == nil || e.NodeId != 123 || e.GroupKeySetId != 55 || e.StatusEntry.State != stateDeletePending {
		t.Fatalf("last node key set push %+v", e)
	}
	if len(d.EndpointGroupIDList()) != 0 || len(d.NodeKeySetList()) != 0 {
		t.Fatalf("entries left: %+v %+v", d.EndpointGroupIDList(), d.NodeKeySetList())
	}
}

func ptr[T any](v T) *T { return &v }

func nodeWithEndpoint(t *testing.T, s *trackingSync) *Datastore {
	t.Helper()
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	d.addEndpointEntry(t.Context(), 1, 123, "endpoint-a")
	return d
}

// TestAddBindingAssignsListIdAndStoresCommittedEntry is :585-608.
func TestAddBindingAssignsListIdAndStoresCommittedEntry(t *testing.T) {
	s := newTrackingSync()
	d := nodeWithEndpoint(t, s)
	mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1111), Endpoint: ptr[datatype.EndpointNumber](2)}))
	if w := s.lastBindingWrite; w == nil || w.nodeID != 123 || w.endpoint != 1 || len(w.entries) != 1 || w.entries[0].StatusEntry.State != statePending {
		t.Fatalf("binding not pushed as the endpoint's list: %+v", w)
	}
	b := d.EndpointBindingList()
	if len(b) != 1 || b[0].NodeId != 123 || b[0].EndpointId != 1 || b[0].Binding.Node == nil || *b[0].Binding.Node != 0x1111 || b[0].StatusEntry.State != stateCommitted {
		t.Fatalf("EndpointBindingList = %+v", b)
	}
}

// TestRemoveBindingSyncsDeletePendingPayload is :610-635.
func TestRemoveBindingSyncsDeletePendingPayload(t *testing.T) {
	s := newTrackingSync()
	d := nodeWithEndpoint(t, s)
	mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}))
	listID := d.EndpointBindingList()[0].ListId
	s.reset()
	mustOK(t, d.RemoveBindingFromEndpointForNode(t.Context(), listID, 123, 1))
	// chip's test reads the DeletePending payload of the single-entry push;
	// here the push is the endpoint's list without the removed target, the
	// port's fetch holding nothing: the empty list.
	if w := s.lastBindingWrite; w == nil || w.nodeID != 123 || w.endpoint != 1 || len(w.entries) != 0 {
		t.Fatalf("last binding push %+v", w)
	}
	if len(d.EndpointBindingList()) != 0 {
		t.Fatalf("EndpointBindingList = %+v", d.EndpointBindingList())
	}
}

var viewCASE = dsdef.DatastoreAccessControlEntryStruct{Privilege: dsdef.DatastoreAccessControlEntryPrivilegeView, AuthMode: dsdef.DatastoreAccessControlEntryAuthModeCase, Subjects: spec.Nullable[[]uint64]{Null: true}, Targets: spec.Nullable[[]dsdef.DatastoreAccessControlTargetStruct]{Null: true}}

// TestAddAclDeduplicatesAndRemoveAclSyncsDeletePayload is :637-666.
func TestAddAclDeduplicatesAndRemoveAclSyncsDeletePayload(t *testing.T) {
	s := newTrackingSync()
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	mustOK(t, d.AddACLToNode(t.Context(), 123, viewCASE))
	acls := d.NodeACLList()
	if len(acls) != 1 || acls[0].StatusEntry.State != stateCommitted {
		t.Fatalf("NodeACLList = %+v", acls)
	}
	listID := acls[0].ListId
	s.reset()
	mustOK(t, d.AddACLToNode(t.Context(), 123, viewCASE))
	if len(d.NodeACLList()) != 1 || s.lastACL != nil {
		t.Fatal("a duplicate ACL entry was added or pushed")
	}
	mustOK(t, d.RemoveACLFromNode(t.Context(), listID, 123))
	if e := s.lastACL; e == nil || e.NodeId != 123 || e.ListId != listID || e.StatusEntry.State != stateDeletePending {
		t.Fatalf("last ACL push %+v", e)
	}
	if len(d.NodeACLList()) != 0 {
		t.Fatalf("NodeACLList = %+v", d.NodeACLList())
	}
}

// deferred runs op with its push held at the port until the returned
// release is called; it waits until the push is held.
func deferred(t *testing.T, s *trackingSync, binding bool, op func() error) (release func()) {
	t.Helper()
	s.deferNext(binding)
	done := make(chan error, 1)
	go func() { done <- op() }()
	<-s.waiting
	return func() {
		close(s.deferred)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// addBindingsBeside adds the bindings to node 123's endpoint 1 while a
// push to that endpoint is held: each add changes the tables at once and
// its push waits for the held one, as the pushes to one endpoint run one
// after the other (Datastore.pushBinding). It returns once every add
// changed the tables; wait reports each add's result after the release.
func addBindingsBeside(t *testing.T, d *Datastore, targets []dsdef.DatastoreBindingTargetStruct) (wait func()) {
	t.Helper()
	errs := make(chan error, len(targets))
	for _, b := range targets {
		go func() { errs <- d.AddBindingToEndpointForNode(context.Background(), 123, 1, b) }()
	}
	synctest.Wait()
	return func() {
		for range targets {
			mustOK(t, <-errs)
		}
	}
}

// TestRemoveBindingIteratorUseAfterFree is :708-749: the removal's commit
// finds the entry by its key after other bindings were added meanwhile.
// chip's delegate completes asynchronously, so the adds return while the
// removal's push is held; here they run beside it (addBindingsBeside).
func TestRemoveBindingIteratorUseAfterFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTrackingSync()
		d := nodeWithEndpoint(t, s)
		mustOK(t, d.AddBindingToEndpointForNode(t.Context(), 123, 1, dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1000), Endpoint: ptr[datatype.EndpointNumber](2)}))
		listID0 := d.EndpointBindingList()[0].ListId
		release := deferred(t, s, true, func() error { return d.RemoveBindingFromEndpointForNode(context.Background(), listID0, 123, 1) })
		var targets []dsdef.DatastoreBindingTargetStruct
		for i := uint64(1); i <= 12; i++ {
			targets = append(targets, dsdef.DatastoreBindingTargetStruct{Node: new(datatype.NodeID(0x2000 + i)), Endpoint: ptr[datatype.EndpointNumber](2)})
		}
		wait := addBindingsBeside(t, d, targets)
		if n := len(d.EndpointBindingList()); n != 13 {
			t.Fatalf("%d bindings listed while the removal is held, want 13", n)
		}
		release()
		wait()
		for _, e := range d.EndpointBindingList() {
			if e.ListId == listID0 {
				t.Fatalf("the removed binding %d is still listed", listID0)
			}
		}
	})
}

// TestRemoveAclIteratorUseAfterFree is :787-827.
func TestRemoveAclIteratorUseAfterFree(t *testing.T) {
	s := newTrackingSync()
	d := newStore(t, s)
	mustOK(t, d.AddPendingNode(t.Context(), 123, "controller-a"))
	mustOK(t, d.AddACLToNode(t.Context(), 123, viewCASE))
	listID0 := d.NodeACLList()[0].ListId
	release := deferred(t, s, false, func() error { return d.RemoveACLFromNode(context.Background(), listID0, 123) })
	for i := uint64(1); i <= 12; i++ {
		mustOK(t, d.AddPendingNode(t.Context(), datatype.NodeID(200+i), "controller-b"))
		mustOK(t, d.AddACLToNode(t.Context(), datatype.NodeID(200+i), viewCASE))
	}
	release()
	for _, e := range d.NodeACLList() {
		if e.NodeId == 123 && e.ListId == listID0 {
			t.Fatalf("the removed ACL entry %d is still listed", listID0)
		}
	}
}

// TestAddBindingBackReferenceMarksWrongEntry is :835-876: the deferred
// commit marks the binding that was pushed, not the newest one.
func TestAddBindingBackReferenceMarksWrongEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTrackingSync()
		d := nodeWithEndpoint(t, s)
		release := deferred(t, s, true, func() error {
			return d.AddBindingToEndpointForNode(context.Background(), 123, 1, dsdef.DatastoreBindingTargetStruct{Node: ptr[datatype.NodeID](0x1000), Endpoint: ptr[datatype.EndpointNumber](2)})
		})
		listID1 := d.EndpointBindingList()[0].ListId
		var targets []dsdef.DatastoreBindingTargetStruct
		for i := uint64(2); i <= 13; i++ {
			targets = append(targets, dsdef.DatastoreBindingTargetStruct{Node: new(datatype.NodeID(0x2000 + i)), Endpoint: ptr[datatype.EndpointNumber](2)})
		}
		wait := addBindingsBeside(t, d, targets)
		release()
		wait()
		found := false
		for _, e := range d.EndpointBindingList() {
			if e.ListId == listID1 {
				found = true
				if e.StatusEntry.State != stateCommitted {
					t.Fatalf("binding %d is %d, want Committed", listID1, e.StatusEntry.State)
				}
			}
		}
		if !found {
			t.Fatalf("binding %d not listed", listID1)
		}
	})
}

// TestOnFabricRemovedWipesDatastoreOnlyForAnchorFabric is :880-941.
func TestOnFabricRemovedWipesDatastoreOnlyForAnchorFabric(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, newTrackingSync())
	mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
	mustOK(t, d.SetAnchorNodeID(ctx, 0xABCD))
	mustOK(t, d.AddGroupKeySetEntry(ctx, dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: 11, EpochKey0: spec.Nullable[[]byte]{Value: []byte{1, 2, 3}}, EpochKey1: spec.Nullable[[]byte]{Null: true}, EpochKey2: spec.Nullable[[]byte]{Null: true}}))
	mustOK(t, d.AddAdmin(ctx, dsdef.DatastoreAdministratorInformationEntryStruct{NodeId: 100, VendorId: 7, FriendlyName: "admin", Icac: []byte{0x0A, 0x0B}}))
	mustOK(t, d.AddPendingNode(ctx, 123, "controller"))
	d.addEndpointEntry(ctx, 1, 123, "endpoint")
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, dsdef.DatastoreBindingTargetStruct{Group: ptr[datatype.GroupID](10)}))
	mustOK(t, d.AddACLToNode(ctx, 123, viewCASE))
	counts := func() [6]int {
		return [6]int{len(d.GroupKeySetList()), len(d.AdminList()), len(d.NodeList()), len(d.NodeACLList()), len(d.EndpointBindingList()), len(d.NodeEndpointList())}
	}
	if err := d.MatterDropFabric(ctx, 2); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if c := counts(); c != [6]int{1, 1, 1, 1, 1, 1} || d.AnchorFabricIndex() != 1 {
		t.Fatalf("another fabric's removal changed the datastore: %v", c)
	}
	if err := d.MatterDropFabric(ctx, 1); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if c := counts(); c != [6]int{} || d.AnchorFabricIndex() != 0 || d.AnchorNodeID() != 0 {
		t.Fatalf("the anchor fabric's removal left %v, anchor %d/%d", c, d.AnchorFabricIndex(), d.AnchorNodeID())
	}
}

// fakeEntry is the minimal entry of :947-968.
type fakeEntry struct {
	key    int
	status dsdef.DatastoreStatusEntryStruct
}

func fakeStatus(e *fakeEntry) *dsdef.DatastoreStatusEntryStruct { return &e.status }

func pending(keys ...int) []fakeEntry {
	out := make([]fakeEntry, len(keys))
	for i, k := range keys {
		out[i] = fakeEntry{key: k, status: dsdef.DatastoreStatusEntryStruct{State: statePending}}
	}
	return out
}

func matchKey(k int) func(fakeEntry) bool { return func(e fakeEntry) bool { return e.key == k } }

// TestMarkEntryCommittedIfFound is the five MarkEntryCommittedIfFoundTest
// cases (:970-1020).
func TestMarkEntryCommittedIfFound(t *testing.T) {
	states := func(es []fakeEntry) []dsdef.DatastoreStateEnum {
		out := make([]dsdef.DatastoreStateEnum, len(es))
		for i, e := range es {
			out[i] = e.status.State
		}
		return out
	}
	eq := func(a, b []dsdef.DatastoreStateEnum) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	t.Run("MarksMatchingEntryCommitted", func(t *testing.T) { // :970-977
		es := pending(1)
		markCommitted(es, fakeStatus, matchKey(1))
		if !eq(states(es), []dsdef.DatastoreStateEnum{stateCommitted}) {
			t.Fatal(states(es))
		}
	})
	t.Run("LeavesNonMatchingEntriesUntouched", func(t *testing.T) { // :979-988
		es := pending(1, 2, 3)
		markCommitted(es, fakeStatus, matchKey(2))
		if !eq(states(es), []dsdef.DatastoreStateEnum{statePending, stateCommitted, statePending}) {
			t.Fatal(states(es))
		}
	})
	t.Run("NoMatchIsNoOp", func(t *testing.T) { // :990-998
		es := pending(1, 2)
		if markCommitted(es, fakeStatus, matchKey(99)) || !eq(states(es), []dsdef.DatastoreStateEnum{statePending, statePending}) {
			t.Fatal(states(es))
		}
	})
	t.Run("EmptyVectorIsNoOp", func(t *testing.T) { // :1000-1008
		if markCommitted([]fakeEntry(nil), fakeStatus, matchKey(1)) {
			t.Fatal("an empty list matched")
		}
	})
	t.Run("MarksOnlyFirstMatch", func(t *testing.T) { // :1010-1020
		es := pending(7, 7)
		markCommitted(es, fakeStatus, matchKey(7))
		if !eq(states(es), []dsdef.DatastoreStateEnum{stateCommitted, statePending}) {
			t.Fatal(states(es))
		}
	})
}
