// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// The datastore's rules as connectedhomeip states them at 043d5633,
// ported by meaning from src/app/server/tests/TestJointFabricDatastore.cpp
// at that commit; a test that ports a case names it.
package jointfabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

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

// The port's calls that change a node, as the member nodes name them.
const (
	callGroup     = "SyncEndpointGroupID"
	callKeySet    = "SyncNodeKeySet"
	callKeys      = "SyncGroupKeySet"
	callBindings  = "SyncBindings"
	callBinding   = "SyncEndpointBindings"
	callACLs      = "SyncACLs"
	callFetchACLs = "FetchACLList"
)

// memberCall is one call that reached a node; removal is an entry's.
type memberCall struct {
	name    string
	node    datatype.NodeID
	keySet  uint16
	removal bool
}

// memberNode is what one node holds. Its lists carry no list ids.
type memberNode struct {
	groups   map[datatype.EndpointNumber][]datatype.GroupID
	bindings map[datatype.EndpointNumber][]dsdef.DatastoreBindingTargetStruct
	keySets  map[uint16]byte // the first byte of epoch key 0
	acl      []aclValue
}

// members is the DatastoreSync of nodes that hold what is written to them
// — chip's TrackingDelegate, whose fetched lists the cases set by hand. A
// call can be refused once and held before the node takes it.
type members struct {
	t *testing.T
	d *Datastore

	mu     sync.Mutex
	nodes  map[datatype.NodeID]*memberNode
	calls  []memberCall
	refuse map[string]error
	hold   map[string]chan struct{}
	// noGroups makes the endpoints lack the Groups cluster.
	noGroups bool
	// needKeys makes a node refuse a group whose key set it lacks.
	needKeys bool
}

func (m *members) node(n datatype.NodeID) *memberNode {
	if m.nodes[n] == nil {
		m.nodes[n] = &memberNode{groups: map[datatype.EndpointNumber][]datatype.GroupID{}, bindings: map[datatype.EndpointNumber][]dsdef.DatastoreBindingTargetStruct{}, keySets: map[uint16]byte{}}
	}
	return m.nodes[n]
}

// take records the call, waits while it is held, and has the node take it.
func (m *members) take(ctx context.Context, c memberCall, apply func(*memberNode)) error {
	m.mu.Lock()
	m.calls = append(m.calls, c)
	hold := m.hold[c.name]
	delete(m.hold, c.name)
	m.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.refuse[c.name]; err != nil {
		delete(m.refuse, c.name)
		return err
	}
	apply(m.node(c.node))
	return nil
}

// holdNext holds the next call of the name until the returned func runs.
func (m *members) holdNext(name string) (release func()) {
	ch := make(chan struct{})
	m.mu.Lock()
	m.hold[name] = ch
	m.mu.Unlock()
	return func() { close(ch); synctest.Wait() }
}

func (m *members) refuseNext(name string, status contract.Status) {
	m.mu.Lock()
	m.refuse[name] = contract.StatusError{Status: status}
	m.mu.Unlock()
}

// taken returns the calls of the name since the last taken.
func (m *members) taken(name string) []memberCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []memberCall
	for _, c := range m.calls {
		if c.name == name {
			out = append(out, c)
		}
	}
	m.calls = nil
	return out
}

func (m *members) SyncEndpointGroupID(ctx context.Context, n datatype.NodeID, e dsdef.DatastoreEndpointGroupIDEntryStruct) error {
	removal := e.StatusEntry.State == stateDeletePending
	if m.needKeys && !removal {
		for _, g := range m.d.GroupList() {
			if g.GroupId == uint64(e.GroupId) && !g.GroupKeySetId.Null && !m.hasKeySet(n, g.GroupKeySetId.Value) {
				return contract.StatusError{Status: contract.StatusConstraintError}
			}
		}
	}
	return m.take(ctx, memberCall{name: callGroup, node: n, removal: removal}, func(node *memberNode) {
		node.groups[e.EndpointId] = slices.DeleteFunc(node.groups[e.EndpointId], func(g datatype.GroupID) bool { return g == e.GroupId })
		if !removal {
			node.groups[e.EndpointId] = append(node.groups[e.EndpointId], e.GroupId)
		}
	})
}

func (m *members) hasKeySet(n datatype.NodeID, id uint16) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.node(n).keySets[id]
	return ok
}

func firstByte(ks dsdef.DatastoreGroupKeySetStruct) byte {
	if ks.EpochKey0.Null || len(ks.EpochKey0.Value) == 0 {
		return 0
	}
	return ks.EpochKey0.Value[0]
}

func (m *members) SyncNodeKeySet(ctx context.Context, n datatype.NodeID, e dsdef.DatastoreNodeKeySetEntryStruct) error {
	removal := e.StatusEntry.State == stateDeletePending
	var key byte
	held := m.d.GroupKeySetList() // as the write starts
	for i := range held {
		if held[i].GroupKeySetId == e.GroupKeySetId {
			key = firstByte(held[i])
		}
	}
	return m.take(ctx, memberCall{name: callKeySet, node: n, keySet: e.GroupKeySetId, removal: removal}, func(node *memberNode) {
		if removal {
			delete(node.keySets, e.GroupKeySetId)
			return
		}
		node.keySets[e.GroupKeySetId] = key
	})
}

func (m *members) SyncGroupKeySet(ctx context.Context, n datatype.NodeID, ks dsdef.DatastoreGroupKeySetStruct) error {
	return m.take(ctx, memberCall{name: callKeys, node: n, keySet: ks.GroupKeySetId}, func(node *memberNode) {
		node.keySets[ks.GroupKeySetId] = firstByte(ks)
	})
}

func (m *members) SyncBindings(ctx context.Context, n datatype.NodeID, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	return m.take(ctx, memberCall{name: callBindings, node: n}, func(node *memberNode) {
		clear(node.bindings)
		for _, e := range entries {
			node.bindings[e.EndpointId] = append(node.bindings[e.EndpointId], e.Binding)
		}
	})
}

func (m *members) SyncEndpointBindings(ctx context.Context, n datatype.NodeID, ep datatype.EndpointNumber, entries []dsdef.DatastoreEndpointBindingEntryStruct) error {
	return m.take(ctx, memberCall{name: callBinding, node: n}, func(node *memberNode) {
		node.bindings[ep] = nil
		for _, e := range entries {
			node.bindings[ep] = append(node.bindings[ep], e.Binding)
		}
	})
}

func (m *members) SyncACLs(ctx context.Context, n datatype.NodeID, entries []dsdef.DatastoreACLEntryStruct) error {
	return m.take(ctx, memberCall{name: callACLs, node: n}, func(node *memberNode) {
		node.acl = nil
		for _, e := range entries {
			node.acl = append(node.acl, aclValueOf(e.AclEntry))
		}
	})
}

func (m *members) FetchEndpointList(context.Context, datatype.NodeID) ([]dsdef.DatastoreEndpointEntryStruct, error) {
	return []dsdef.DatastoreEndpointEntryStruct{{EndpointId: 1}}, nil
}

func (m *members) FetchEndpointGroupList(_ context.Context, n datatype.NodeID, ep datatype.EndpointNumber) ([]dsdef.DatastoreGroupInformationEntryStruct, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.noGroups {
		return nil, contract.StatusError{Status: contract.StatusUnsupportedCluster}
	}
	var out []dsdef.DatastoreGroupInformationEntryStruct
	for _, g := range m.node(n).groups[ep] {
		out = append(out, dsdef.DatastoreGroupInformationEntryStruct{GroupId: uint64(g)})
	}
	return out, nil
}

func (m *members) FetchEndpointBindingList(_ context.Context, n datatype.NodeID, ep datatype.EndpointNumber) ([]dsdef.DatastoreEndpointBindingEntryStruct, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]dsdef.DatastoreEndpointBindingEntryStruct, len(m.node(n).bindings[ep]))
	for i, b := range m.node(n).bindings[ep] {
		out[i] = dsdef.DatastoreEndpointBindingEntryStruct{EndpointId: ep, Binding: b}
	}
	return out, nil
}

func (m *members) FetchGroupKeySetList(_ context.Context, n datatype.NodeID) ([]uint16, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.node(n).keySets)), nil
}

func (m *members) FetchGroupKeySet(_ context.Context, _ datatype.NodeID, id uint16) (dsdef.DatastoreGroupKeySetStruct, error) {
	return dsdef.DatastoreGroupKeySetStruct{GroupKeySetId: id}, nil
}

// FetchACLList answers an empty list as null, as a node does.
func (m *members) FetchACLList(_ context.Context, n datatype.NodeID) ([]dsdef.DatastoreACLEntryStruct, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.refuse[callFetchACLs]; err != nil {
		delete(m.refuse, callFetchACLs)
		return nil, err
	}
	out := make([]dsdef.DatastoreACLEntryStruct, len(m.node(n).acl))
	for i, v := range m.node(n).acl {
		out[i].AclEntry = v.encode()
		out[i].AclEntry.Subjects.Null, out[i].AclEntry.Targets.Null = len(v.Subjects) == 0, len(v.Targets) == 0
	}
	return out, nil
}

// seedACL stores a Committed entry in the datastore and on the node.
func (m *members) seedACL(n datatype.NodeID, listID uint16, v aclValue) {
	m.d.mu.Lock()
	m.d.t.ACLs = append(m.d.t.ACLs, aclEntry{NodeID: n, ListID: listID, aclValue: v.clone(), StatusEntry: dsdef.DatastoreStatusEntryStruct{State: stateCommitted}})
	m.d.mu.Unlock()
	m.mu.Lock()
	m.node(n).acl = append(m.node(n).acl, v.clone())
	m.mu.Unlock()
}

func (m *members) nodeACL(n datatype.NodeID) []aclValue {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.node(n).acl)
}

// wantNodeACL fails unless the node's ACL is these values, in any order.
func (m *members) wantNodeACL(n datatype.NodeID, want ...aclValue) {
	m.t.Helper()
	got := m.nodeACL(n)
	if len(got) != len(want) || slices.ContainsFunc(want, func(v aclValue) bool { return !slices.ContainsFunc(got, v.equal) }) {
		m.t.Errorf("the ACL of node %d is %+v, want %+v", n, got, want)
	}
}

// acl returns the datastore's entry, failing without one.
func (m *members) acl(n datatype.NodeID, listID uint16) aclEntry {
	m.t.Helper()
	m.d.mu.Lock()
	defer m.d.mu.Unlock()
	e := find(m.d.t.ACLs, aclAt(n, listID))
	if e == nil {
		m.t.Fatalf("no ACL entry %d of node %d", listID, n)
	}
	return *e
}

func (m *members) hasACL(n datatype.NodeID, listID uint16) bool {
	m.d.mu.Lock()
	defer m.d.mu.Unlock()
	return find(m.d.t.ACLs, aclAt(n, listID)) != nil
}

// keySetState is the state of the node's key set entry, false for none.
func (m *members) keySetState(n datatype.NodeID, id uint16) (dsdef.DatastoreStatusEntryStruct, bool) {
	for _, e := range m.d.NodeKeySetList() {
		if e.NodeId == n && e.GroupKeySetId == id {
			return e.StatusEntry, true
		}
	}
	return dsdef.DatastoreStatusEntryStruct{}, false
}

func (m *members) nodeState(n datatype.NodeID) dsdef.DatastoreStateEnum {
	m.t.Helper()
	for _, e := range m.d.NodeList() {
		if e.NodeId == n {
			return e.CommissioningStatusEntry.State
		}
	}
	m.t.Fatalf("no node %d", n)
	return 0
}

// start runs an operation beside the test until it waits or returned; the
// returned func waits for its result.
func start(op func() error) (result func() error) {
	done := make(chan error, 1)
	go func() { done <- op() }()
	synctest.Wait()
	return func() error { return <-done }
}

func wantState(t *testing.T, what string, got dsdef.DatastoreStatusEntryStruct, state dsdef.DatastoreStateEnum, code contract.Status) {
	t.Helper()
	if got.State != state || got.FailureCode != code {
		t.Errorf("%s is %v with FailureCode %v, want %v with %v", what, got.State, got.FailureCode, state, code)
	}
}

// newMembers is a datastore with node 123, its endpoint 1, and group 10 of
// CAT 0x2345 version 1 with Operate (SetUpCatGroup).
func newMembers(t *testing.T) (*Datastore, *members) {
	t.Helper()
	m := &members{t: t, nodes: map[datatype.NodeID]*memberNode{}, refuse: map[string]error{}, hold: map[string]chan struct{}{}}
	m.d = catGroup(t, m)
	m.d.addEndpointEntry(t.Context(), 1, 123, "endpoint-a")
	return m.d, m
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
// (TestJointFabricDatastore.cpp:4078), UpdateGroupRejectsCatVersionZero (:4061) and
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

// keySetWithKey is key set id with epoch key 0 of the byte k.
func keySetWithKey(id uint16, k byte) dsdef.DatastoreGroupKeySetStruct {
	ks := keySet(id)
	ks.EpochKey0.Value = bytes.Repeat([]byte{k}, 16)
	return ks
}

// groupWithKeySet gives group 10 the key set id, held by the datastore.
func groupWithKeySet(t *testing.T, d *Datastore, id uint16) {
	t.Helper()
	mustOK(t, d.AddGroupKeySetEntry(t.Context(), keySetWithKey(id, 'A')))
	req := catUpdate(nullU16(), nullU16(), nil)
	req.GroupKeySetId = u16(id)
	mustOK(t, d.UpdateGroup(t.Context(), req))
}

// TestUpdateGroupKeySetChangeSendsRemovalOfOldKeySet is the case of that
// name (TestJointFabricDatastore.cpp:2269) with three members: every member gets the new key set and
// loses the replaced one.
func TestUpdateGroupKeySetChangeSendsRemovalOfOldKeySet(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	groupWithKeySet(t, d, 5)
	mustOK(t, d.AddGroupKeySetEntry(ctx, keySet(6)))
	nodes := []datatype.NodeID{123, 124, 125}
	for _, n := range nodes {
		d.addEndpointEntry(ctx, 1, n, "e")
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, n, 1, 10))
	}
	req := catUpdate(nullU16(), nullU16(), nil)
	req.GroupKeySetId = u16(6)
	mustOK(t, d.UpdateGroup(ctx, req))
	for _, n := range nodes {
		if ids, _ := m.FetchGroupKeySetList(ctx, n); !slices.Equal(ids, []uint16{6}) {
			t.Errorf("node %d holds key sets %v, want 6 alone", n, ids)
		}
		if st, ok := m.keySetState(n, 6); !ok || st.State != stateCommitted {
			t.Errorf("node %d's entry of key set 6: %+v, %v", n, st, ok)
		}
	}
	if n := len(d.NodeKeySetList()); n != len(nodes) {
		t.Errorf("NodeKeySetList has %d entries, want %d", n, len(nodes))
	}
}

// TestDatastoreValidatesBeforeItChanges is AddKeySetRejectsEpochKeyOfWrongLength
// (TestJointFabricDatastore.cpp:599), AddKeySetRejectsUnknownSecurityPolicy (:626),
// UpdateKeySetRejectsEpochKeyOfWrongLength (:650),
// AddGroupRejectsCatOrVersionOutOfRange (:4137) and
// AddRejectsDuplicateAndUndefinedNodeId (:4820).
func TestDatastoreValidatesBeforeItChanges(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	groupWithKeySet(t, d, 5)
	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
	m.taken("")
	badPolicy, shortKey := keySetWithKey(7, 'B'), keySetWithKey(7, 'B')
	badPolicy.GroupKeySecurityPolicy = 7
	shortKey.EpochKey0.Value = shortKey.EpochKey0.Value[:15]
	heldPolicy, heldKey := badPolicy, shortKey
	heldPolicy.GroupKeySetId, heldKey.GroupKeySetId = 5, 5
	group := func(cat, version uint16) dsdef.AddGroupRequest {
		req := addGroup(11, u16(cat))
		req.GroupCatVersion = u16(version)
		return req
	}
	for name, op := range map[string]func() error{
		"AddKeySet, unknown policy":     func() error { return d.AddGroupKeySetEntry(ctx, badPolicy) },
		"AddKeySet, 15-byte key":        func() error { return d.AddGroupKeySetEntry(ctx, shortKey) },
		"UpdateKeySet, unknown policy":  func() error { return d.UpdateGroupKeySetEntry(ctx, heldPolicy) },
		"UpdateKeySet, 15-byte key":     func() error { return d.UpdateGroupKeySetEntry(ctx, heldKey) },
		"AddGroup, CAT 0":               func() error { return d.AddGroup(ctx, group(0, 1)) },
		"AddGroup, administrator CAT":   func() error { return d.AddGroup(ctx, group(AdminCATIdentifier, 1)) },
		"AddGroup, CAT version 0":       func() error { return d.AddGroup(ctx, group(0x2346, 0)) },
		"AddGroup, CAT version 65535":   func() error { return d.AddGroup(ctx, group(0x2346, 0xFFFF)) },
		"AddPendingNode, node 0":        func() error { return d.AddPendingNode(ctx, 0, "n") },
		"AddPendingNode, a second time": func() error { return d.AddPendingNode(ctx, 123, "n") },
	} {
		if err := op(); statusOf(err) != contract.StatusConstraintError {
			t.Errorf("%s: %v, want CONSTRAINT_ERROR", name, err)
		}
	}
	if ks := d.GroupKeySetList(); len(ks) != 1 || firstByte(ks[0]) != 'A' || len(d.GroupList()) != 1 || len(d.NodeList()) != 1 {
		t.Errorf("a refused operation changed the datastore: %+v, %d groups, %d nodes", ks, len(d.GroupList()), len(d.NodeList()))
	}
	if st, _ := m.keySetState(123, 5); st.State != stateCommitted {
		t.Errorf("a refused UpdateKeySet left the node's entry %+v", st)
	}
	if calls := m.taken(callKeySet); len(calls) != 0 {
		t.Errorf("a refused UpdateKeySet reached the node: %+v", calls)
	}
	mustOK(t, d.AddGroup(ctx, group(0xFFFD, 0xFFFE)))
}

// TestFailedSyncIsRecordedAndRetried is FailedAclRemovalRecordsCommitFailedAndKeepsRemovalIntent
// (TestJointFabricDatastore.cpp:1387), FailedAclRemovalIsRemovedByNextRefresh (:1407),
// FailedAclAddRecordsCommitFailed (:1430), the timeout of the single-entry sync of
// SyncTimeoutAndBusyRecordMatchingFailureCode (:1451; its BUSY and its failing
// list write are not run) and RefreshRetriesRecoverableCommitFailedAcl (:1343).
// The entries are recorded as there; the host's method returns the failed sync
// as ErrSync, where chip's RemoveACLFromNode (:1396) and AddACLToNode (:1442),
// the bodies of the commands, return CHIP_NO_ERROR.
func TestFailedSyncIsRecordedAndRetried(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	keep, gone := aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{1}}, aclValue{Privilege: privManage, AuthMode: authCASE, Subjects: []uint64{0x1111}}
	m.seedACL(123, 7, gone)

	m.refuseNext(callACLs, contract.StatusTimeout)
	if err := d.RemoveACLFromNode(ctx, 7, 123); !errors.Is(err, ErrSync) {
		t.Errorf("RemoveACLFromNode = %v, want ErrSync", err)
	}
	e := m.acl(123, 7)
	wantState(t, "the removal", e.StatusEntry, stateCommitFailed, contract.StatusTimeout)
	if !e.Removing {
		t.Error("the failed removal is no removal any more")
	}
	m.mu.Lock()
	m.refuse[callACLs] = fmt.Errorf("the node: %w", context.DeadlineExceeded)
	m.mu.Unlock()
	if err := d.AddACLToNode(ctx, 123, keep.encode()); !errors.Is(err, ErrSync) {
		t.Errorf("AddACLToNode = %v, want ErrSync", err)
	}
	wantState(t, "the add", m.acl(123, 8).StatusEntry, stateCommitFailed, contract.StatusTimeout)

	mustOK(t, d.RefreshNode(ctx, 123))
	m.wantNodeACL(123, keep)
	if m.hasACL(123, 7) {
		t.Error("the refresh kept the removed entry")
	}
	wantState(t, "the add", m.acl(123, 8).StatusEntry, stateCommitted, 0)
}

// TestRefreshDropsRefusedEntries is RefreshDropsUnrecoverableCommitFailedAcl
// (TestJointFabricDatastore.cpp:1328), RefreshDropsUnrecoverableCommitFailedBinding (:1359) and
// RefreshDropsUnrecoverableEndpointGroupFailure (:2183).
func TestRefreshDropsRefusedEntries(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	m.refuseNext(callACLs, contract.StatusConstraintError)
	_ = d.AddACLToNode(ctx, 123, viewCASE)
	m.refuseNext(callBinding, contract.StatusResourceExhausted)
	_ = d.AddBindingToEndpointForNode(ctx, 123, 1, dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(10))})
	m.refuseNext(callGroup, contract.StatusConstraintError)
	_ = d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10)
	if len(d.NodeACLList()) != 1 || len(d.EndpointBindingList()) != 1 || len(d.EndpointGroupIDList()) != 1 {
		t.Fatal("the refused adds are not listed")
	}
	m.taken("")
	mustOK(t, d.RefreshNode(ctx, 123))
	if len(d.NodeACLList()) != 0 || len(d.EndpointBindingList()) != 0 || len(d.EndpointGroupIDList()) != 0 {
		t.Errorf("the refresh kept %+v, %+v, %+v", d.NodeACLList(), d.EndpointBindingList(), d.EndpointGroupIDList())
	}
	// Nothing to have and nothing to remove: no write of the bindings.
	if calls := m.taken(callBindings); len(calls) != 0 {
		t.Errorf("SyncBindings called with nothing to write: %+v", calls)
	}
	if st := m.nodeState(123); st != stateCommitted {
		t.Errorf("node is %v", st)
	}
}

// TestRefreshBlamesAWriteOnTheOnlyNewEntry is FailedRefreshAclWriteRecordsStatusOnOnlyNewEntry
// (TestJointFabricDatastore.cpp:1750) and FailedRemovalWhoseRefreshWriteFailsIsRetriedLater (:1671).
func TestRefreshBlamesAWriteOnTheOnlyNewEntry(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	m.seedACL(123, 5, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{0x1111}})
	m.seedACL(123, 7, aclValue{Privilege: privManage, AuthMode: authCASE, Subjects: []uint64{0x3333}})
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RemoveACLFromNode(ctx, 7, 123)
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.AddACLToNode(ctx, 123, viewCASE) // list id 8
	m.taken("")

	m.refuseNext(callACLs, contract.StatusResourceExhausted)
	if err := d.RefreshNode(ctx, 123); !errors.Is(err, ErrSync) {
		t.Errorf("RefreshNode = %v, want ErrSync", err)
	}
	wantState(t, "the only new entry", m.acl(123, 8).StatusEntry, stateCommitFailed, contract.StatusResourceExhausted)
	wantState(t, "the entry being removed", m.acl(123, 7).StatusEntry, stateCommitFailed, contract.StatusFailure)
	wantState(t, "the entry the node had", m.acl(123, 5).StatusEntry, stateCommitted, 0)
	if e := m.acl(123, 7); !e.Removing {
		t.Error("the removal is no removal any more")
	}
	if calls := m.taken(callACLs); len(calls) != 1 {
		t.Errorf("%d writes, want the refresh's alone", len(calls))
	}
	if st := m.nodeState(123); st != statePending {
		t.Errorf("node is %v", st)
	}
	mustOK(t, d.RefreshNode(ctx, 123))
	m.wantNodeACL(123, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{0x1111}})
}

// tooMany refuses an ACL of more than one entry — a node one of two new
// entries does not fit on.
type tooMany struct{ *members }

func (n tooMany) SyncACLs(ctx context.Context, node datatype.NodeID, entries []dsdef.DatastoreACLEntryStruct) error {
	if len(entries) > 1 {
		return contract.StatusError{Status: contract.StatusResourceExhausted}
	}
	return n.members.SyncACLs(ctx, node, entries)
}

// TestRefusedRefreshWriteSyncsEachNewEntryAlone is FailedRefreshAclWriteSyncsEachNewEntryOnItsOwn
// (TestJointFabricDatastore.cpp:1704): the node's one status for the list drops no entry; each is sent
// alone after the refresh and gets its own.
func TestRefusedRefreshWriteSyncsEachNewEntryAlone(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	for _, s := range []uint64{0x1111, 0x2222} {
		m.refuseNext(callACLs, contract.StatusTimeout)
		_ = d.AddACLToNode(ctx, 123, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{s}}.encode())
	}
	d.sync = tooMany{m}
	if err := d.RefreshNode(ctx, 123); !errors.Is(err, ErrSync) {
		t.Errorf("RefreshNode = %v, want ErrSync", err)
	}
	wantState(t, "the entry that fits", m.acl(123, 0).StatusEntry, stateCommitted, 0)
	wantState(t, "the entry that does not", m.acl(123, 1).StatusEntry, stateCommitFailed, contract.StatusResourceExhausted)
	mustOK(t, d.RefreshNode(ctx, 123))
	if m.hasACL(123, 1) {
		t.Error("the refresh kept the entry the node refused for good")
	}
	m.wantNodeACL(123, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{0x1111}})
}

// TestRefreshRunsItsLaterStagesAfterAFailure is BindingStageFailureStillRunsAclStage
// (TestJointFabricDatastore.cpp:1873) and RefreshCommitsNodeWhenGroupFetchFails (:3795).
func TestRefreshRunsItsLaterStagesAfterAFailure(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(10))}))
	m.taken("")
	m.refuseNext(callBindings, contract.StatusTimeout)
	if err := d.RefreshNode(ctx, 123); !errors.Is(err, ErrSync) {
		t.Errorf("RefreshNode = %v, want ErrSync", err)
	}
	if calls := m.taken(callACLs); len(calls) != 1 {
		t.Errorf("%d ACL writes after the refused bindings, want 1", len(calls))
	}
	if st := m.nodeState(123); st != statePending {
		t.Errorf("node is %v after a failed stage", st)
	}
	m.mu.Lock()
	m.noGroups = true
	m.mu.Unlock()
	mustOK(t, d.RefreshNode(ctx, 123))
	if st := m.nodeState(123); st != stateCommitted || len(d.EndpointGroupIDList()) != 1 {
		t.Errorf("node is %v, memberships %+v", st, d.EndpointGroupIDList())
	}
}

// TestRefreshReleasesTheNodeWhenAFetchFails is
// RefreshReleasesGuardOnFetchFailure (TestJointFabricDatastore.cpp:1827 at
// 043d5633): a refresh whose ACL cannot be read leaves the node Pending, and the
// next one runs. chip's case leaves out what the first call returns.
func TestRefreshReleasesTheNodeWhenAFetchFails(t *testing.T) {
	d, m := newMembers(t)
	m.refuseNext(callFetchACLs, contract.StatusTimeout)
	if err := d.RefreshNode(t.Context(), 123); !errors.Is(err, ErrSync) {
		t.Errorf("refresh = %v, want ErrSync", err)
	}
	if st := m.nodeState(123); st != statePending {
		t.Errorf("the node is %v after the failed fetch, want Pending", st)
	}
	mustOK(t, d.RefreshNode(t.Context(), 123))
	if st := m.nodeState(123); st != stateCommitted {
		t.Errorf("the node is %v after the next refresh, want Committed", st)
	}
}

// TestRefreshReleasesTheNode is RefreshReleasesGuardOnSyncStartFailure
// (TestJointFabricDatastore.cpp:1843), here with the ACL write refused, and
// RefreshOfUnknownNodeReleasesGuard (:1861).
func TestRefreshReleasesTheNode(t *testing.T) {
	d, m := newMembers(t)
	if err := d.RefreshNode(t.Context(), 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("refresh of an unknown node: %v", err)
	}
	m.refuseNext(callACLs, contract.StatusFailure)
	if err := d.RefreshNode(t.Context(), 123); !errors.Is(err, ErrSync) {
		t.Errorf("refresh = %v", err)
	}
	mustOK(t, d.RefreshNode(t.Context(), 123))
	if len(d.queues) != 0 || d.refresh != nil {
		t.Errorf("queues %v, refresh %v left", d.queues, d.refresh)
	}
}

// TestRefreshAdoptsWhatTheNodeHas is RefreshAdoptsOutOfBandAclWithFreshListId
// (TestJointFabricDatastore.cpp:1991), RefreshMatchesFetchedAclsByValue (:1972) and
// RefreshErasesRemovalTheNodeAlreadyCompleted (:2062).
func TestRefreshAdoptsWhatTheNodeHas(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	known, done, foreign := aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{1, 2}}, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{3}}, aclValue{Privilege: privManage, AuthMode: authCASE, Subjects: []uint64{4}}
	m.seedACL(123, 7, known)
	m.seedACL(123, 9, done)
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RemoveACLFromNode(ctx, 9, 123)
	reordered := aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{2, 1}}
	m.mu.Lock()
	m.node(123).acl = []aclValue{reordered, foreign}
	m.mu.Unlock()
	mustOK(t, d.RefreshNode(ctx, 123))
	if e := m.acl(123, 7); e.StatusEntry.State != stateCommitted {
		t.Errorf("the known entry %+v", e)
	}
	if e := m.acl(123, 10); !e.equal(foreign) || e.StatusEntry.State != stateCommitted {
		t.Errorf("the node's own entry %+v", e)
	}
	if n := len(d.NodeACLList()); n != 2 {
		t.Errorf("%d entries, want 2: %+v", n, d.NodeACLList())
	}
}

// TestRefusedRemovalIsRemovedWhenFoundAgain is UnrecoverableAclRemovalFailureIsRemovedAtNextRefresh
// (TestJointFabricDatastore.cpp:2293), UnrecoverableBindingRemovalFailureIsReaddedAsDeletePending
// (:2470), UnrecoverableEndpointGroupRemovalFailureIsReaddedAsDeletePending
// (:2505) and UnrecoverableKeySetRemovalFailureIsRemovedAtNextRefresh
// (:2530): the refresh drops the entries, and the next one removes what the
// node still has instead of taking it over.
func TestRefusedRemovalIsRemovedWhenFoundAgain(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	groupWithKeySet(t, d, 55)
	binding := dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(10))}
	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, binding))
	mustOK(t, d.AddACLToNode(ctx, 123, viewCASE))
	for _, c := range []string{callGroup, callKeySet, callBinding, callACLs} {
		m.refuseNext(c, contract.StatusConstraintError)
	}
	_ = d.RemoveGroupIDFromEndpointForNode(ctx, 123, 1, 10)
	_ = d.RemoveBindingFromEndpointForNode(ctx, d.EndpointBindingList()[0].ListId, 123, 1)
	_ = d.RemoveACLFromNode(ctx, d.NodeACLList()[0].ListId, 123)
	held := func() (groups, bindings, keySets, acls int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		n := m.node(123)
		return len(n.groups[1]), len(n.bindings[1]), len(n.keySets), len(n.acl)
	}
	if g, b, k, a := held(); g != 1 || b != 1 || k != 1 || a != 1 {
		t.Fatalf("the node lost entries it refused to lose: %d %d %d %d", g, b, k, a)
	}
	// The binding and ACL writes of the first refresh take the entries from
	// the node; put them back, as a node that restored its state.
	m.mu.Lock()
	acl := slices.Clone(m.node(123).acl)
	m.mu.Unlock()
	mustOK(t, d.RefreshNode(ctx, 123))
	if len(d.EndpointGroupIDList())+len(d.EndpointBindingList())+len(d.NodeKeySetList())+len(d.NodeACLList()) != 0 {
		t.Errorf("the first refresh kept a refused removal")
	}
	m.mu.Lock()
	m.node(123).acl = acl
	m.mu.Unlock()
	m.taken("")
	mustOK(t, d.RefreshNode(ctx, 123))
	if g, b, k, a := held(); g+b+k+a != 0 {
		t.Errorf("the second refresh left %d %d %d %d on the node", g, b, k, a)
	}
	if len(d.EndpointGroupIDList())+len(d.EndpointBindingList())+len(d.NodeKeySetList())+len(d.NodeACLList()) != 0 {
		t.Errorf("the second refresh took the node's copies over")
	}

	// UnrecoverableAclRemovalTombstoneDroppedWhenNodeIsClean (TestJointFabricDatastore.cpp:2323): the
	// node was clean once, so the value added there now is its own.
	mustOK(t, d.RefreshNode(ctx, 123))
	m.mu.Lock()
	m.node(123).acl = acl
	m.mu.Unlock()
	mustOK(t, d.RefreshNode(ctx, 123))
	if a := d.NodeACLList(); len(a) != 1 || a[0].StatusEntry.State != stateCommitted {
		t.Errorf("the entry added on the node: %+v", a)
	}
}

// TestRefreshWithAFullACLList is RefreshWithFullAclListAdoptsIntoRoomOfDroppedEntry
// (TestJointFabricDatastore.cpp:2398) and RefreshWithFullAclListRemovesTombstonedValue (:2435); that a
// refresh without room writes nothing is TestAddGroupAndMergesAreBounded.
func TestRefreshWithAFullACLList(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	mustOK(t, d.AddPendingNode(ctx, 0xB, "node-b"))
	buried := aclValue{Privilege: privManage, AuthMode: authCASE, Subjects: []uint64{0x1111}}
	m.seedACL(123, 7, buried)
	m.refuseNext(callACLs, contract.StatusConstraintError)
	_ = d.RemoveACLFromNode(ctx, 7, 123)
	mustOK(t, d.RefreshNode(ctx, 123)) // buries 7
	m.mu.Lock()
	m.node(123).acl = []aclValue{buried}
	m.mu.Unlock()
	for id := uint16(100); len(d.NodeACLList()) < MaxACLs; id++ {
		m.seedACL(0xB, id, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{uint64(id)}})
	}
	mustOK(t, d.RefreshNode(ctx, 123))
	m.wantNodeACL(123)
	if n := len(d.NodeACLList()); n != MaxACLs {
		t.Errorf("%d entries", n)
	}

	// The room of an entry the refresh drops takes the node's own.
	d.mu.Lock()
	last := &d.t.ACLs[len(d.t.ACLs)-1]
	last.NodeID, last.StatusEntry = 123, dsdef.DatastoreStatusEntryStruct{State: stateCommitFailed, FailureCode: contract.StatusConstraintError}
	d.mu.Unlock()
	foreign := aclValue{Privilege: privManage, AuthMode: authCASE, Subjects: []uint64{0x2222}}
	m.mu.Lock()
	m.node(123).acl = []aclValue{foreign}
	m.mu.Unlock()
	mustOK(t, d.RefreshNode(ctx, 123))
	m.wantNodeACL(123, foreign)
	if n := len(d.NodeACLList()); n != MaxACLs {
		t.Errorf("%d entries", n)
	}
}

// TestAddCancelsPendingRemoval is AddCancelsPendingAclRemoval (TestJointFabricDatastore.cpp:2557),
// AddCancelsPendingBindingRemoval (:2618) and
// AddCancelsPendingEndpointGroupRemoval (:2647).
func TestAddCancelsPendingRemoval(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	binding := dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(10))}
	groupWithKeySet(t, d, 55)
	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, binding))
	mustOK(t, d.AddACLToNode(ctx, 123, viewCASE))
	aclID, bindingID := d.NodeACLList()[0].ListId, d.EndpointBindingList()[0].ListId
	for _, c := range []string{callGroup, callKeySet, callBinding, callACLs} {
		m.refuseNext(c, contract.StatusTimeout)
	}
	_ = d.RemoveGroupIDFromEndpointForNode(ctx, 123, 1, 10)
	_ = d.RemoveBindingFromEndpointForNode(ctx, bindingID, 123, 1)
	_ = d.RemoveACLFromNode(ctx, aclID, 123)

	mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
	mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, binding))
	mustOK(t, d.AddACLToNode(ctx, 123, viewCASE))
	mustOK(t, d.RefreshNode(ctx, 123))
	if a := d.NodeACLList(); len(a) != 1 || a[0].ListId != aclID || a[0].StatusEntry.State != stateCommitted {
		t.Errorf("NodeACLList = %+v", a)
	}
	if b := d.EndpointBindingList(); len(b) != 1 || b[0].ListId != bindingID || b[0].StatusEntry.State != stateCommitted {
		t.Errorf("EndpointBindingList = %+v", b)
	}
	if g := d.EndpointGroupIDList(); len(g) != 1 || g[0].StatusEntry.State != stateCommitted {
		t.Errorf("EndpointGroupIDList = %+v", g)
	}
	if st, ok := m.keySetState(123, 55); !ok || st.State != stateCommitted {
		t.Errorf("the key set entry %+v, %v", st, ok)
	}
	if ids, _ := m.FetchGroupKeySetList(ctx, 123); !slices.Equal(ids, []uint16{55}) {
		t.Errorf("the node holds key sets %v", ids)
	}
}

// TestReAddDuringRemovalRunsAfterIt is ReAddDuringNodeKeySetRemovalRunsAfterIt
// (TestJointFabricDatastore.cpp:2723), ReAddDuringEndpointGroupRemovalRunsAfterIt (:2675) and
// AddDuringInFlightAclRemovalKeepsEntry (:3516).
func TestReAddDuringRemovalRunsAfterIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := t.Context()
		groupWithKeySet(t, d, 55)
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
		mustOK(t, d.AddACLToNode(ctx, 123, viewCASE))
		release := m.holdNext(callGroup)
		removed := start(func() error { return d.RemoveGroupIDFromEndpointForNode(ctx, 123, 1, 10) })
		added := start(func() error { return d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10) })
		if g := d.EndpointGroupIDList(); len(g) != 1 || g[0].StatusEntry.State != statePending {
			t.Errorf("the re-added membership %+v", g)
		}
		release()
		mustOK(t, removed())
		mustOK(t, added())
		if ids, _ := m.FetchGroupKeySetList(ctx, 123); !slices.Equal(ids, []uint16{55}) {
			t.Errorf("the node holds key sets %v, want 55", ids)
		}
		if g, _ := m.FetchEndpointGroupList(ctx, 123, 1); len(g) != 1 {
			t.Errorf("the node's groups %+v", g)
		}
		if g := d.EndpointGroupIDList(); len(g) != 1 || g[0].StatusEntry.State != stateCommitted {
			t.Errorf("EndpointGroupIDList = %+v", g)
		}

		release = m.holdNext(callACLs)
		removed = start(func() error { return d.RemoveACLFromNode(ctx, d.NodeACLList()[0].ListId, 123) })
		added = start(func() error { return d.AddACLToNode(ctx, 123, viewCASE) })
		release()
		mustOK(t, removed())
		mustOK(t, added())
		m.wantNodeACL(123, aclValueOf(viewCASE))
		if a := d.NodeACLList(); len(a) != 1 || a[0].StatusEntry.State != stateCommitted {
			t.Errorf("NodeACLList = %+v", a)
		}
	})
}

// TestGroupWaitsForItsKeySet is GroupAddWaitsForFailedKeySet (TestJointFabricDatastore.cpp:2774) and
// FailedKeySetWriteHoldsBackGroupAddDespiteQueuedUpdate (:2893).
func TestGroupWaitsForItsKeySet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := t.Context()
		groupWithKeySet(t, d, 11)
		m.refuseNext(callKeySet, contract.StatusTimeout)
		release := m.holdNext(callKeySet)
		added := start(func() error { return d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10) })
		updated := start(func() error { return d.UpdateGroupKeySetEntry(ctx, keySetWithKey(11, 'B')) })
		release()
		if err := added(); !errors.Is(err, ErrSync) {
			t.Errorf("AddGroupIDToEndpointForNode = %v, want ErrSync", err)
		}
		mustOK(t, updated())
		if calls := m.taken(callGroup); len(calls) != 0 {
			t.Errorf("the group reached a node without its key set: %+v", calls)
		}
		if g := d.EndpointGroupIDList(); g[0].StatusEntry.State != statePending {
			t.Errorf("the membership %+v", g[0])
		}
		if st, _ := m.keySetState(123, 11); st.State != stateCommitted {
			t.Errorf("the key set entry %+v", st)
		}
		mustOK(t, d.RefreshNode(ctx, 123))
		if g := d.EndpointGroupIDList(); g[0].StatusEntry.State != stateCommitted {
			t.Errorf("the membership after the refresh %+v", g[0])
		}
	})
}

// TestKeySetUpdatedDuringItsWrite is KeySetUpdatedDuringItsWriteIsWrittenAgain
// (TestJointFabricDatastore.cpp:2814), UpdateKeySetStoresKeySetThenSyncsNodeEntries (:568) and
// RefreshKeySetWriteDoesNotCommitUpdateMadeDuringIt (:2935).
func TestKeySetUpdatedDuringItsWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := t.Context()
		mustOK(t, d.AddGroupKeySetEntry(ctx, keySetWithKey(11, 'A')))
		mustOK(t, d.ForceAddNodeKeySetEntry(ctx, 11, 123))
		onNode := func() byte { m.mu.Lock(); defer m.mu.Unlock(); return m.node(123).keySets[11] }

		release := m.holdNext(callKeySet)
		first := start(func() error { return d.UpdateGroupKeySetEntry(ctx, keySetWithKey(11, 'B')) })
		second := m.holdNextAfter(callKeySet, release, func() func() error {
			return start(func() error { return d.UpdateGroupKeySetEntry(ctx, keySetWithKey(11, 'C')) })
		})
		if k := onNode(); k != 'B' {
			t.Errorf("the node holds key %c, want B", k)
		}
		if st, _ := m.keySetState(123, 11); st.State != statePending {
			t.Errorf("the write of B committed the entry updated to C: %+v", st)
		}
		mustOK(t, first())
		mustOK(t, second())
		if st, _ := m.keySetState(123, 11); st.State != stateCommitted || onNode() != 'C' {
			t.Errorf("entry %+v, key %c", st, onNode())
		}

		m.refuseNext(callKeySet, contract.StatusTimeout)
		_ = d.UpdateGroupKeySetEntry(ctx, keySetWithKey(11, 'D'))
		release = m.holdNext(callKeys)
		refreshed := start(func() error { return d.RefreshNode(ctx, 123) })
		second = m.holdNextAfter(callKeySet, release, func() func() error {
			return start(func() error { return d.UpdateGroupKeySetEntry(ctx, keySetWithKey(11, 'E')) })
		})
		if st, _ := m.keySetState(123, 11); st.State != statePending || onNode() != 'D' {
			t.Errorf("entry %+v, key %c, want D written and E pending", st, onNode())
		}
		mustOK(t, refreshed())
		mustOK(t, second())
		if onNode() != 'E' {
			t.Errorf("the node holds key %c, want E", onNode())
		}
	})
}

// holdNextAfter starts op while the first call is held, holds the next call
// of the name, releases the first, and returns op's result; the second hold
// is released with it.
func (m *members) holdNextAfter(name string, release func(), op func() func() error) (result func() error) {
	res := op()
	releaseSecond := m.holdNext(name)
	release()
	return func() error { releaseSecond(); return res() }
}

// TestRefreshSyncsOnlyItsNodesKeySets is RefreshSyncsOnlyTheRefreshingNodesKeySets
// (TestJointFabricDatastore.cpp:3137), RefreshErasesKeySetRemovalTheNodeDoesNotNeed (:3225) and
// RefreshErasesRemovalOfKeySetNoLongerStored (:3261).
func TestRefreshSyncsOnlyItsNodesKeySets(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	mustOK(t, d.AddPendingNode(ctx, 0xB, "node-b"))
	for _, id := range []uint16{55, 56} {
		mustOK(t, d.AddGroupKeySetEntry(ctx, keySet(id)))
	}
	seed := func(n datatype.NodeID, id uint16, state dsdef.DatastoreStateEnum, code contract.Status) {
		var e nodeKeySetEntry
		e.NodeId, e.GroupKeySetId, e.StatusEntry = n, id, dsdef.DatastoreStatusEntryStruct{State: state, FailureCode: code}
		d.t.NodeKeySets = append(d.t.NodeKeySets, e)
	}
	seed(123, 55, statePending, 0)
	seed(123, 60, stateDeletePending, 0) // nobody holds key set 60
	seed(0xB, 55, statePending, 0)
	seed(0xB, 56, stateCommitFailed, contract.StatusConstraintError)
	mustOK(t, d.RefreshNode(ctx, 123))
	m.mu.Lock()
	for _, c := range m.calls {
		if c.node == 0xB || c.name == callKeySet {
			t.Errorf("the refresh of node 123 called %+v", c)
		}
	}
	m.mu.Unlock()
	if st, _ := m.keySetState(123, 55); st.State != stateCommitted {
		t.Errorf("node 123's key set %+v", st)
	}
	if _, ok := m.keySetState(123, 60); ok {
		t.Error("the removal of a key set the node does not hold is still listed")
	}
	if st, _ := m.keySetState(0xB, 55); st.State != statePending {
		t.Errorf("node 0xB's key set %+v", st)
	}
	if _, ok := m.keySetState(0xB, 56); !ok {
		t.Error("the refresh of node 123 dropped node 0xB's entry")
	}
}

// fillQueue has node 123 take one removal and MaxQueuedNodeSyncs wait
// (FillSyncQueue).
func fillQueue(t *testing.T, d *Datastore, m *members) (release func()) {
	t.Helper()
	d.mu.Lock()
	for id := range uint16(MaxQueuedNodeSyncs + 1) {
		d.t.ACLs = append(d.t.ACLs, aclEntry{NodeID: 123, ListID: 1000 + id, aclValue: aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{uint64(id)}}, StatusEntry: dsdef.DatastoreStatusEntryStruct{State: stateCommitted}})
	}
	d.mu.Unlock()
	m.mu.Lock()
	m.node(123).acl = []aclValue{{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{0}}}
	m.mu.Unlock()
	unhold := m.holdNext(callACLs)
	results := make([]func() error, MaxQueuedNodeSyncs+1)
	for i := range results {
		results[i] = start(func() error { return d.RemoveACLFromNode(context.Background(), 1000+uint16(i), 123) })
	}
	return func() {
		unhold()
		for _, r := range results {
			mustOK(t, r())
		}
	}
}

// TestFullQueueIsBusy is RemovalWhenSyncQueueFullIsBusyAndChangesNothing
// (TestJointFabricDatastore.cpp:3299), AddWhenSyncQueueFullIsBusyAndChangesNothing (:3320),
// UpdateGroupWhenSyncQueueFullIsBusyAndChangesNothing (:3695) and
// RefreshNodeIsBusyWhileSyncQueued (:3427).
func TestFullQueueIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := t.Context()
		groupWithKeySet(t, d, 55)
		mustOK(t, d.AddGroupIDToEndpointForNode(ctx, 123, 1, 10))
		mustOK(t, d.AddBindingToEndpointForNode(ctx, 123, 1, dsdef.DatastoreBindingTargetStruct{Group: new(datatype.GroupID(10))}))
		group := aclValue{Privilege: privOperate, AuthMode: authGroup, Subjects: []uint64{10}}
		m.seedACL(123, 100, group)
		release := fillQueue(t, d, m)
		before, _ := json.Marshal(d.t)
		other := new(datatype.GroupID(11))
		for name, op := range map[string]func() error{
			"RemoveACLFromNode": func() error { return d.RemoveACLFromNode(ctx, 100, 123) },
			"AddACLToNode":      func() error { return d.AddACLToNode(ctx, 123, viewCASE) },
			"AddBindingToEndpointForNode": func() error {
				return d.AddBindingToEndpointForNode(ctx, 123, 1, dsdef.DatastoreBindingTargetStruct{Group: other})
			},
			"RemoveBindingFromEndpoint": func() error {
				return d.RemoveBindingFromEndpointForNode(ctx, d.EndpointBindingList()[0].ListId, 123, 1)
			},
			"RemoveGroupIDFromEndpoint":       func() error { return d.RemoveGroupIDFromEndpointForNode(ctx, 123, 1, 10) },
			"UpdateGroup":                     func() error { return d.UpdateGroup(ctx, catUpdate(nullU16(), nullU16(), new(privManage))) },
			"UpdateGroupKeySetEntry":          func() error { return d.UpdateGroupKeySetEntry(ctx, keySetWithKey(55, 'B')) },
			"RefreshNode of a node in motion": func() error { return d.RefreshNode(ctx, 123) },
		} {
			if err := op(); statusOf(err) != contract.StatusBusy {
				t.Errorf("%s = %v, want BUSY", name, err)
			}
		}
		if after, _ := json.Marshal(d.t); !bytes.Equal(before, after) {
			t.Errorf("a BUSY operation changed the datastore\n%s\n%s", before, after)
		}
		d.addEndpointEntry(ctx, 1, 124, "of another node") // whose queue is its own
		mustOK(t, d.AddBindingToEndpointForNode(ctx, 124, 1, dsdef.DatastoreBindingTargetStruct{Group: other}))
		release()
		mustOK(t, d.UpdateGroup(ctx, catUpdate(nullU16(), nullU16(), new(privManage))))
		if len(d.queues) != 0 {
			t.Errorf("%d queues left", len(d.queues))
		}
	})
}

// TestSyncsOfDifferentNodesRunSideBySide is AclSyncsOnDifferentNodesRunConcurrently
// (TestJointFabricDatastore.cpp:3407) and SyncQueuedDuringRefreshRunsAfterIt (:3443).
func TestSyncsOfDifferentNodesRunSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := t.Context()
		mustOK(t, d.AddPendingNode(ctx, 124, "node-b"))
		release := m.holdNext(callACLs)
		refreshed := start(func() error { return d.RefreshNode(ctx, 123) })
		waiting := start(func() error { return d.AddACLToNode(ctx, 123, viewCASE) })
		mustOK(t, d.AddACLToNode(ctx, 124, viewCASE))
		if err := d.RefreshNode(ctx, 124); !errors.Is(err, ErrRefreshBusy) {
			t.Errorf("a second refresh = %v", err)
		}
		m.wantNodeACL(123)
		release()
		mustOK(t, refreshed())
		mustOK(t, waiting())
		m.wantNodeACL(123, aclValueOf(viewCASE))
		if st := m.nodeState(123); st != stateCommitted {
			t.Errorf("node is %v", st)
		}
	})
}

// TestUpdateGroupRewritesTheGroupsSubjects is the UpdateGroup subject cases
// (TestJointFabricDatastore.cpp:3846-4059): UpdateGroupRewritesCatSubjectToNewVersion,
// UpdateGroupIgnoresCaseSubjectEqualToGroupId,
// UpdateGroupRewritesOnCatIdentifierChange,
// UpdateGroupRewritesEntryLeftAtOlderVersion,
// UpdateGroupLeavesUnrelatedSubjectsOnVersionBump,
// UpdateGroupSplitsMixedEntryOnPermissionChange,
// UpdateGroupStillUpdatesGroupAuthPrivilege and
// UpdateGroupVersionBumpLeavesGroupAuthEntryAlone.
func TestUpdateGroupRewritesTheGroupsSubjects(t *testing.T) {
	const cat, other = 0x2345, 0xDEADBEEF
	v := func(p dsdef.DatastoreAccessControlEntryPrivilegeEnum, mode dsdef.DatastoreAccessControlEntryAuthModeEnum, subjects ...uint64) aclValue {
		return aclValue{Privilege: p, AuthMode: mode, Subjects: subjects}
	}
	for _, c := range []struct {
		name   string
		before aclValue
		update dsdef.UpdateGroupRequest
		want   []aclValue
	}{
		{"new version", v(privOperate, authCASE, catSubject(cat, 1)), catUpdate(nullU16(), u16(2), nil), []aclValue{v(privOperate, authCASE, catSubject(cat, 2))}},
		{"new identifier", v(privOperate, authCASE, catSubject(cat, 1)), catUpdate(u16(0x3456), nullU16(), nil), []aclValue{v(privOperate, authCASE, catSubject(0x3456, 1))}},
		{"entry left at another version", v(privOperate, authCASE, catSubject(cat, 7)), catUpdate(nullU16(), u16(3), nil), []aclValue{v(privOperate, authCASE, catSubject(cat, 3))}},
		{"two versions become one", v(privOperate, authCASE, catSubject(cat, 1), catSubject(cat, 7)), catUpdate(nullU16(), u16(3), nil), []aclValue{v(privOperate, authCASE, catSubject(cat, 3))}},
		{"other subjects stay", v(privView, authCASE, catSubject(cat, 1), other), catUpdate(nullU16(), u16(2), nil), []aclValue{v(privView, authCASE, catSubject(cat, 2), other)}},
		{"a CASE node id is not the group's id", v(privOperate, authCASE, 10), catUpdate(nullU16(), u16(2), new(privManage)), []aclValue{v(privOperate, authCASE, 10)}},
		{"a version leaves a Group entry", v(privView, authGroup, 10), catUpdate(nullU16(), u16(2), nil), []aclValue{v(privView, authGroup, 10)}},
		{"a permission reaches a Group entry", v(privOperate, authGroup, 10), catUpdate(nullU16(), nullU16(), new(privManage)), []aclValue{v(privManage, authGroup, 10)}},
		{"a permission splits a mixed entry", v(privOperate, authCASE, catSubject(cat, 1), other), catUpdate(nullU16(), nullU16(), new(privManage)), []aclValue{v(privOperate, authCASE, other), v(privManage, authCASE, catSubject(cat, 1))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, m := newMembers(t)
			m.seedACL(123, 5, c.before)
			mustOK(t, d.UpdateGroup(t.Context(), c.update))
			m.wantNodeACL(123, c.want...)
			if a := d.NodeACLList(); len(a) != len(c.want) {
				t.Errorf("NodeACLList = %+v", a)
			}
			for _, e := range d.NodeACLList() {
				if e.StatusEntry.State != stateCommitted {
					t.Errorf("entry %+v", e)
				}
			}
			if m.acl(123, 5).Superseded != nil { // CommitClearsSupersededValue (TestJointFabricDatastore.cpp:3655)
				t.Error("the superseded value outlived the commit")
			}
		})
	}
}

// TestUpdateGroupLeavesEntryBeingRemoved is UpdateGroupDoesNotSplitEntryBeingRemoved
// (TestJointFabricDatastore.cpp:3971) and UpdateGroupDoesNotRewriteEntryBeingRemoved (:4002).
func TestUpdateGroupLeavesEntryBeingRemoved(t *testing.T) {
	d, m := newMembers(t)
	ctx := t.Context()
	v := aclValue{Privilege: privOperate, AuthMode: authCASE, Subjects: []uint64{catSubject(0x2345, 1), 0xDEADBEEF}}
	m.seedACL(123, 5, v)
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RemoveACLFromNode(ctx, 5, 123)
	m.taken("")
	mustOK(t, d.UpdateGroup(ctx, catUpdate(nullU16(), u16(2), new(privManage))))
	if e := m.acl(123, 5); !e.equal(v) || !e.Removing || e.Superseded != nil {
		t.Errorf("the entry being removed is now %+v", e)
	}
	if calls := m.taken(callACLs); len(calls) != 0 || len(d.NodeACLList()) != 1 {
		t.Errorf("calls %+v, NodeACLList %+v", calls, d.NodeACLList())
	}
}

// TestUpdateGroupWithoutRoomToSplit: the split would take the node past
// MaxACLs entries (JointFabricDatastore.cpp:2093-2102, for the whole list).
func TestUpdateGroupWithoutRoomToSplit(t *testing.T) {
	d, m := newMembers(t)
	v := aclValue{Privilege: privOperate, AuthMode: authCASE, Subjects: []uint64{catSubject(0x2345, 1), 0xDEADBEEF}}
	m.seedACL(123, 5, v)
	for id := uint16(100); len(d.NodeACLList()) < MaxACLs; id++ {
		m.seedACL(123, id, aclValue{Privilege: privView, AuthMode: authCASE, Subjects: []uint64{uint64(id)}})
	}
	if err := d.UpdateGroup(t.Context(), catUpdate(nullU16(), nullU16(), new(privManage))); statusOf(err) != contract.StatusResourceExhausted {
		t.Errorf("UpdateGroup = %v, want RESOURCE_EXHAUSTED", err)
	}
	if e := m.acl(123, 5); !e.equal(v) || d.GroupList()[0].GroupPermission != privOperate {
		t.Errorf("the refused update changed %+v, %+v", e, d.GroupList()[0])
	}
}

// TestUpdatesReplaceWhatTheNodeHolds is BackToBackUpdatesKeepOldestSupersededValue
// (TestJointFabricDatastore.cpp:3611), BackToBackUpdatesReplaceTheValueTheNodeHolds (:3632),
// RemovingEntryWithPendingUpdateSendsSupersededValue (:3714),
// RemovalRemovesValueLeftByInFlightUpdate (:4191),
// FailedCatRewriteIsRetriedAsReplaceAtRefresh (:4162),
// RefreshAclWriteDoesNotCommitUpdateMadeDuringIt (:3670) and
// RemovalRemovesValueLeftByRefreshAclWrite (:4219): however updates,
// failures and removals interleave, the node ends with the entry's value
// alone, or without any of its values.
func TestUpdatesReplaceWhatTheNodeHolds(t *testing.T) {
	version := func(d *Datastore, v uint16) func() error {
		return func() error { return d.UpdateGroup(context.Background(), catUpdate(nullU16(), u16(v), nil)) }
	}
	at := func(v uint16) aclValue {
		return aclValue{Privilege: privOperate, AuthMode: authCASE, Subjects: []uint64{catSubject(0x2345, v)}}
	}
	for _, first := range []string{"taken", "refused", "refresh"} {
		for _, remove := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, removed %v", first, remove), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d, m := newMembers(t)
					ctx := context.Background()
					m.seedACL(123, 5, at(1))
					var release func()
					var one func() error
					if first == "refresh" {
						m.refuseNext(callACLs, contract.StatusTimeout)
						_ = version(d, 2)()
						release = m.holdNext(callACLs)
						one = start(func() error { return d.RefreshNode(ctx, 123) })
					} else {
						release = m.holdNext(callACLs)
						one = start(version(d, 2))
						if first == "refused" {
							m.refuseNext(callACLs, contract.StatusTimeout)
						}
					}
					two := start(version(d, 3))
					three := func() error { return nil }
					if remove {
						three = start(func() error { return d.RemoveACLFromNode(ctx, 5, 123) })
					}
					release()
					if err := one(); (err != nil) != (first == "refused") {
						t.Errorf("the first update = %v", err)
					}
					mustOK(t, two())
					mustOK(t, three())
					if remove {
						m.wantNodeACL(123)
						if m.hasACL(123, 5) {
							t.Error("the removed entry is listed")
						}
						return
					}
					m.wantNodeACL(123, at(3))
					if e := m.acl(123, 5); e.StatusEntry.State != stateCommitted || e.Superseded != nil {
						t.Errorf("entry %+v", e)
					}
				})
			})
		}
	}
}

// TestRefreshOfAnUpdateTheNodeRefused is RefreshRestoresAclWhoseUpdateFailedForGood
// (TestJointFabricDatastore.cpp:3736), RefreshDoesNotReadoptSupersededValue (:2019) and
// RefreshKeepsRemovalWhileNodeHoldsSupersededValue (:3768).
func TestRefreshOfAnUpdateTheNodeRefused(t *testing.T) {
	before := aclValue{Privilege: privOperate, AuthMode: authGroup, Subjects: []uint64{10}}
	after := before
	after.Privilege = privManage
	for _, c := range []struct {
		status contract.Status
		want   aclValue
	}{{contract.StatusConstraintError, before}, {contract.StatusTimeout, after}} {
		d, m := newMembers(t)
		m.seedACL(123, 7, before)
		m.refuseNext(callACLs, c.status)
		_ = d.UpdateGroup(t.Context(), catUpdate(nullU16(), nullU16(), new(privManage)))
		mustOK(t, d.RefreshNode(t.Context(), 123))
		m.wantNodeACL(123, c.want)
		if e := m.acl(123, 7); !e.equal(c.want) || e.StatusEntry.State != stateCommitted || e.Superseded != nil || len(d.NodeACLList()) != 1 {
			t.Errorf("after %v: %+v of %d entries", c.status, e, len(d.NodeACLList()))
		}
	}

	d, m := newMembers(t)
	m.seedACL(123, 7, before)
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.UpdateGroup(t.Context(), catUpdate(nullU16(), nullU16(), new(privManage)))
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RemoveACLFromNode(t.Context(), 7, 123)
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RefreshNode(t.Context(), 123)
	if e := m.acl(123, 7); !e.Removing {
		t.Errorf("the removal was taken for done: %+v", e)
	}
	mustOK(t, d.RefreshNode(t.Context(), 123))
	m.wantNodeACL(123)
	if len(d.NodeACLList()) != 0 {
		t.Errorf("NodeACLList = %+v", d.NodeACLList())
	}
}

// TestWipeDropsTheQueues is FabricRemovalIgnoresSyncCompletingAfterIt
// (TestJointFabricDatastore.cpp:4261) and FabricRemovalDuringRefreshReleasesIt (:4301).
func TestWipeDropsTheQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, m := newMembers(t)
		ctx := context.Background()
		mustOK(t, d.SetAnchorFabricIndex(ctx, 1))
		release := m.holdNext(callACLs)
		refreshed := start(func() error { return d.RefreshNode(ctx, 123) })
		queued := start(func() error { return d.AddACLToNode(ctx, 123, viewCASE) })
		mustOK(t, d.MatterDropFabric(ctx, 1))
		mustOK(t, d.AddPendingNode(ctx, 123, "of another fabric"))
		mustOK(t, d.RefreshNode(ctx, 123))
		held := m.holdNext(callACLs)
		again := start(func() error { return d.AddACLToNode(ctx, 123, viewCASE) })
		m.taken("")
		release() // the old refresh ends beside the new sync
		if err := refreshed(); !errors.Is(err, ErrNotFound) {
			t.Errorf("the wiped refresh = %v", err)
		}
		if err := queued(); !errors.Is(err, ErrNotFound) {
			t.Errorf("the wiped sync = %v", err)
		}
		if calls := m.taken(callACLs); len(calls) != 0 {
			t.Errorf("a sync of the removed fabric reached the node: %+v", calls)
		}
		if a := d.NodeACLList(); len(a) != 1 || a[0].StatusEntry.State != statePending {
			t.Errorf("NodeACLList = %+v", a)
		}
		held()
		mustOK(t, again())
		if len(d.queues) != 0 || d.refresh != nil {
			t.Errorf("queues %v, refresh %v left", d.queues, d.refresh)
		}
	})
}

// TestRefreshStampsTheNode: the node's entry carries the time of its last
// change of state, and keeps it while there is no time (JointFabricDatastore.cpp:1715-1736).
func TestRefreshStampsTheNode(t *testing.T) {
	d, _ := newMembers(t)
	now, timed := uint32(1000), true
	d.AttachMatterTime(func() (uint32, bool) { return now, timed })
	stamp := func() uint32 {
		mustOK(t, d.RefreshNode(t.Context(), 123))
		return d.NodeList()[0].CommissioningStatusEntry.UpdateTimestamp
	}
	if got := stamp(); got != 1000 {
		t.Errorf("UpdateTimestamp = %d, want 1000", got)
	}
	now, timed = 0, false
	if got := stamp(); got != 1000 {
		t.Errorf("UpdateTimestamp = %d without a time, want the last one", got)
	}
}

// TestRemovalSurvivesARestart: a removal that failed and a superseded value
// are in the stored record; a record without those fields loads.
func TestRemovalSurvivesARestart(t *testing.T) {
	d, m := newMembers(t)
	m.seedACL(123, 7, aclValue{Privilege: privOperate, AuthMode: authGroup, Subjects: []uint64{10}})
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.UpdateGroup(t.Context(), catUpdate(nullU16(), nullU16(), new(privManage)))
	m.refuseNext(callACLs, contract.StatusTimeout)
	_ = d.RemoveACLFromNode(t.Context(), 7, 123)
	b, err := json.Marshal(d.t)
	mustOK(t, err)
	var again tables
	mustOK(t, json.Unmarshal(b, &again))
	if e := again.ACLs[0]; !e.Removing || e.Superseded == nil || e.Superseded.Privilege != privOperate || e.Privilege != privManage {
		t.Errorf("the restored entry %+v", e)
	}
	const earlier = `{"status":{},"bindings":[{"NodeId":1,"EndpointId":2,"ListId":3,"Binding":{"Group":4},"StatusEntry":{"State":1}}],"acls":[{"NodeID":1,"ListID":5,"Privilege":3,"AuthMode":2,"Subjects":[6],"Targets":null,"StatusEntry":{"State":1}}]}`
	var old tables
	mustOK(t, json.Unmarshal([]byte(earlier), &old))
	if b := old.Bindings[0]; b.NodeId != 1 || b.ListId != 3 || *b.Binding.Group != 4 || b.StatusEntry.State != stateCommitted {
		t.Errorf("binding %+v", b)
	}
	if a := old.ACLs[0]; a.ListID != 5 || a.Privilege != privOperate || !slices.Equal(a.Subjects, []uint64{6}) {
		t.Errorf("ACL %+v", a)
	}
}

// TestEditACL is the AclEntryValueEquals and ApplyAclEdit cases
// (TestJointFabricDatastore.cpp:4475-4682), without PrivilegeMatters (:4530);
// RemoveMatchesNullTargetsAgainstEmpty (:4647) is run as an add.
func TestEditACL(t *testing.T) {
	v := func(subjects ...uint64) aclValue {
		return aclValue{Privilege: privView, AuthMode: authCASE, Subjects: subjects}
	}
	entry := func(v aclValue, state dsdef.DatastoreStateEnum) dsdef.DatastoreACLEntryStruct {
		return dsdef.DatastoreACLEntryStruct{AclEntry: v.encode(), StatusEntry: dsdef.DatastoreStatusEntryStruct{State: state}}
	}
	null := entry(v(), stateCommitted)
	null.AclEntry.Subjects.Null, null.AclEntry.Targets.Null = true, true
	for _, c := range []struct {
		name       string
		current    []dsdef.DatastoreACLEntryStruct
		edit       dsdef.DatastoreACLEntryStruct
		superseded *aclValue
		want       []aclValue
		changed    bool
	}{
		{"add", nil, entry(v(1), statePending), nil, []aclValue{v(1)}, true},
		{"add again, reordered", []dsdef.DatastoreACLEntryStruct{entry(v(1, 2), 0)}, entry(v(2, 1), statePending), nil, []aclValue{v(1, 2)}, false},
		{"null lists are empty ones", []dsdef.DatastoreACLEntryStruct{null}, entry(v(), statePending), nil, []aclValue{v()}, false},
		{"replace", []dsdef.DatastoreACLEntryStruct{entry(v(1), 0), entry(v(9), 0)}, entry(v(2), statePending), new(v(1)), []aclValue{v(9), v(2)}, true},
		{"replace what is gone", []dsdef.DatastoreACLEntryStruct{entry(v(9), 0)}, entry(v(2), statePending), new(v(1)), []aclValue{v(9), v(2)}, true},
		{"remove every equal entry", []dsdef.DatastoreACLEntryStruct{entry(v(1), 0), entry(v(9), 0), entry(v(1), 0)}, entry(v(1), stateDeletePending), nil, []aclValue{v(9)}, true},
		{"remove with the superseded value", []dsdef.DatastoreACLEntryStruct{entry(v(1), 0), entry(v(2), 0)}, entry(v(2), stateDeletePending), new(v(1)), nil, true},
		{"remove what is gone", []dsdef.DatastoreACLEntryStruct{entry(v(9), 0)}, entry(v(1), stateDeletePending), nil, []aclValue{v(9)}, false},
		{"repeats count", []dsdef.DatastoreACLEntryStruct{entry(v(1, 1, 2), 0)}, entry(v(1, 2, 2), statePending), nil, []aclValue{v(1, 1, 2), v(1, 2, 2)}, true},
	} {
		got, changed := editACL(c.current, c.edit, c.superseded)
		if changed != c.changed || !slices.EqualFunc(got, c.want, func(e dsdef.DatastoreACLEntryStruct, w aclValue) bool { return aclValueOf(e.AclEntry).equal(w) }) {
			t.Errorf("%s: %+v, changed %v", c.name, got, changed)
		}
	}
	target := func(cluster datatype.ClusterID, ep datatype.EndpointNumber) dsdef.DatastoreAccessControlTargetStruct {
		return dsdef.DatastoreAccessControlTargetStruct{Cluster: spec.ValueOf(cluster), Endpoint: spec.ValueOf(ep), DeviceType: spec.Nullable[datatype.DeviceTypeID]{Null: true}}
	}
	a, b := v(1), v(1)
	a.Targets, b.Targets = []dsdef.DatastoreAccessControlTargetStruct{target(6, 1), target(8, 2)}, []dsdef.DatastoreAccessControlTargetStruct{target(8, 2), target(6, 1)}
	if !a.equal(b) {
		t.Error("the order of targets matters")
	}
	b.Targets[0].Endpoint.Null = true
	if a.equal(b) {
		t.Error("a null endpoint equals endpoint 2")
	}
}
