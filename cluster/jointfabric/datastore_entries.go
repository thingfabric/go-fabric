// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jointfabric

import (
	"cmp"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/datatype"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/server/JointFabricDatastore.cpp and JointFabricDatastore.h:
//     which entries of a node are equal, and the edit one entry is to a
//     node's list.

// syncState is what the datastore knows of an entry beside what the
// cluster reports.
type syncState struct {
	// Removing says the entry is on its way out of its node. The reported
	// state cannot say it alone: a removal that failed reads CommitFailed,
	// like an add that failed.
	Removing bool `json:"removing,omitempty"`
	// rev names the value the entry last took. A sync that started with
	// another rev delivered an older value and commits nothing. It is
	// never stored: a sync does not outlive the process.
	rev uint64
}

func (s *syncState) state() *syncState { return s }

// The datastore's lists whose entries are synced to a node. Each entry is
// the cluster's struct, so its JSON record is the one earlier builds wrote.
type (
	groupEntry struct {
		dsdef.DatastoreEndpointGroupIDEntryStruct
		syncState
	}
	bindingEntry struct {
		dsdef.DatastoreEndpointBindingEntryStruct
		syncState
	}
	nodeKeySetEntry struct {
		dsdef.DatastoreNodeKeySetEntryStruct
		syncState
	}
	// aclEntry is a NodeACLList entry, its subjects and targets as lists.
	aclEntry struct {
		NodeID datatype.NodeID
		ListID uint16
		aclValue
		StatusEntry dsdef.DatastoreStatusEntryStruct
		syncState
		// Superseded is the value the node still holds while an update of
		// the entry has not reached it: the update replaces it, a refresh
		// does not take it for an entry of its own.
		Superseded *aclValue `json:"superseded,omitempty"`
	}
)

// aclValue is an ACL entry as a node holds it — without a list id, so the
// value is all that identifies it there.
type aclValue struct {
	Privilege dsdef.DatastoreAccessControlEntryPrivilegeEnum
	AuthMode  dsdef.DatastoreAccessControlEntryAuthModeEnum
	Subjects  []uint64
	Targets   []dsdef.DatastoreAccessControlTargetStruct
}

func (e *groupEntry) status() *dsdef.DatastoreStatusEntryStruct      { return &e.StatusEntry }
func (e *bindingEntry) status() *dsdef.DatastoreStatusEntryStruct    { return &e.StatusEntry }
func (e *nodeKeySetEntry) status() *dsdef.DatastoreStatusEntryStruct { return &e.StatusEntry }
func (e *aclEntry) status() *dsdef.DatastoreStatusEntryStruct        { return &e.StatusEntry }

func (e *groupEntry) node() datatype.NodeID      { return e.NodeId }
func (e *bindingEntry) node() datatype.NodeID    { return e.NodeId }
func (e *nodeKeySetEntry) node() datatype.NodeID { return e.NodeId }
func (e *aclEntry) node() datatype.NodeID        { return e.NodeID }

// synced is the pointer to an entry of one of the four lists.
type synced[E any] interface {
	*E
	node() datatype.NodeID
	status() *dsdef.DatastoreStatusEntryStruct
	state() *syncState
}

// removing reports whether the entry is on its way out.
func removing[E any, P synced[E]](e P) bool {
	return e.state().Removing || e.status().State == stateDeletePending
}

// requestRemoval marks the entry DeletePending. The intent outlives a
// removal that fails, so a refresh removes the entry instead of writing it
// back; adding the entry again ends it.
func requestRemoval[E any, P synced[E]](e P) {
	e.status().State = stateDeletePending
	e.state().Removing = true
}

// requestSync marks the entry Pending with a new revision: an entry that
// was being removed is added again, and a sync in flight for an older
// value no longer commits it.
func requestSync[E any, P synced[E]](e P, rev uint64) {
	e.status().State, e.status().FailureCode = statePending, 0
	e.state().Removing, e.state().rev = false, rev
}

// The entry at a key, and the entries of a node.

func groupAt(node datatype.NodeID, endpoint datatype.EndpointNumber, group datatype.GroupID) func(*groupEntry) bool {
	return func(e *groupEntry) bool {
		return e.NodeId == node && e.EndpointId == endpoint && e.GroupId == group
	}
}

func bindingAt(node datatype.NodeID, endpoint datatype.EndpointNumber, listID uint16) func(*bindingEntry) bool {
	return func(e *bindingEntry) bool {
		return e.NodeId == node && e.EndpointId == endpoint && e.ListId == listID
	}
}

func bindingWith(node datatype.NodeID, endpoint datatype.EndpointNumber, target dsdef.DatastoreBindingTargetStruct) func(*bindingEntry) bool {
	return func(e *bindingEntry) bool {
		return e.NodeId == node && e.EndpointId == endpoint && bindingMatches(e.Binding, target)
	}
}

func keySetAt(node datatype.NodeID, id uint16) func(*nodeKeySetEntry) bool {
	return func(e *nodeKeySetEntry) bool { return e.NodeId == node && e.GroupKeySetId == id }
}

func aclAt(node datatype.NodeID, listID uint16) func(*aclEntry) bool {
	return func(e *aclEntry) bool { return e.NodeID == node && e.ListID == listID }
}

// find returns the first entry pred matches, nil for none. The pointer is
// into the list: it is good until the list changes.
func find[E any](list []E, pred func(*E) bool) *E {
	for i := range list {
		if pred(&list[i]) {
			return &list[i]
		}
	}
	return nil
}

// entriesOf counts the node's entries.
func entriesOf[E any, P synced[E]](list []E, node datatype.NodeID) int {
	n := 0
	for i := range list {
		if P(&list[i]).node() == node {
			n++
		}
	}
	return n
}

// drop removes the entries pred matches and reports whether there were any.
func drop[E any](list *[]E, pred func(*E) bool) bool {
	n := len(*list)
	*list = slices.DeleteFunc(*list, func(e E) bool { return pred(&e) })
	return len(*list) != n
}

func groupList(entries []groupEntry) []dsdef.DatastoreEndpointGroupIDEntryStruct {
	out := make([]dsdef.DatastoreEndpointGroupIDEntryStruct, len(entries))
	for i := range entries {
		out[i] = entries[i].DatastoreEndpointGroupIDEntryStruct
	}
	return out
}

func bindingList(entries []bindingEntry) []dsdef.DatastoreEndpointBindingEntryStruct {
	out := make([]dsdef.DatastoreEndpointBindingEntryStruct, len(entries))
	for i := range entries {
		out[i] = entries[i].Clone()
	}
	return out
}

func nodeKeySetList(entries []nodeKeySetEntry) []dsdef.DatastoreNodeKeySetEntryStruct {
	out := make([]dsdef.DatastoreNodeKeySetEntryStruct, len(entries))
	for i := range entries {
		out[i] = entries[i].DatastoreNodeKeySetEntryStruct
	}
	return out
}

func encodeACLs(acls []aclEntry) []dsdef.DatastoreACLEntryStruct {
	out := make([]dsdef.DatastoreACLEntryStruct, len(acls))
	for i := range acls {
		out[i] = acls[i].encode()
	}
	return out
}

// encode is the entry as the attribute and a sync carry it: the lists
// never null.
func (e *aclEntry) encode() dsdef.DatastoreACLEntryStruct {
	return dsdef.DatastoreACLEntryStruct{NodeId: e.NodeID, ListId: e.ListID, StatusEntry: e.StatusEntry, AclEntry: e.aclValue.encode()}
}

func (v aclValue) encode() dsdef.DatastoreAccessControlEntryStruct {
	return dsdef.DatastoreAccessControlEntryStruct{
		Privilege: v.Privilege, AuthMode: v.AuthMode,
		Subjects: spec.Nullable[[]uint64]{Value: slices.Clone(v.Subjects)},
		Targets:  spec.Nullable[[]dsdef.DatastoreAccessControlTargetStruct]{Value: slices.Clone(v.Targets)},
	}
}

func (v aclValue) clone() aclValue {
	v.Subjects, v.Targets = slices.Clone(v.Subjects), slices.Clone(v.Targets)
	return v
}

// aclValueOf is the value of an entry a command or a node reports, a null
// list as an empty one: a node reports an empty list as null.
func aclValueOf(e dsdef.DatastoreAccessControlEntryStruct) aclValue {
	v := aclValue{Privilege: e.Privilege, AuthMode: e.AuthMode}
	if !e.Subjects.Null {
		v.Subjects = slices.Clone(e.Subjects.Value)
	}
	if !e.Targets.Null {
		v.Targets = slices.Clone(e.Targets.Value)
	}
	return v
}

// equal compares the values as a node matches them: subjects and targets
// in any order, repeats counted (detail::AclEntryValueEquals,
// JointFabricDatastore.cpp:2748-2766 at 043d5633).
func (v aclValue) equal(o aclValue) bool {
	if v.Privilege != o.Privilege || v.AuthMode != o.AuthMode || len(v.Targets) != len(o.Targets) {
		return false
	}
	if !slices.Equal(slices.Sorted(slices.Values(v.Subjects)), slices.Sorted(slices.Values(o.Subjects))) {
		return false
	}
	return slices.EqualFunc(
		slices.SortedFunc(slices.Values(v.Targets), compareTargets),
		slices.SortedFunc(slices.Values(o.Targets), compareTargets),
		func(a, b dsdef.DatastoreAccessControlTargetStruct) bool { return compareTargets(a, b) == 0 })
}

// compareTargets orders ACL targets; equal ones name the same cluster,
// endpoint and device type, a null field equal to a null one only.
func compareTargets(a, b dsdef.DatastoreAccessControlTargetStruct) int {
	return cmp.Or(compareNullable(a.Cluster, b.Cluster), compareNullable(a.Endpoint, b.Endpoint), compareNullable(a.DeviceType, b.DeviceType))
}

func compareNullable[T cmp.Ordered](a, b spec.Nullable[T]) int {
	switch {
	case a.Null && b.Null:
		return 0
	case a.Null:
		return -1
	case b.Null:
		return 1
	}
	return cmp.Compare(a.Value, b.Value)
}

// editACL is a node's ACL after the sync of one entry, and whether that
// differs from current. A DeletePending entry leaves the list, with the
// value it superseded; any other replaces the superseded value and is
// there once (detail::ApplyAclEdit, JointFabricDatastore.cpp:2768-2800 at
// 043d5633).
func editACL(current []dsdef.DatastoreACLEntryStruct, e dsdef.DatastoreACLEntryStruct, superseded *aclValue) ([]dsdef.DatastoreACLEntryStruct, bool) {
	value, removal := aclValueOf(e.AclEntry), e.StatusEntry.State == stateDeletePending
	held := false
	out := make([]dsdef.DatastoreACLEntryStruct, 0, len(current)+1)
	for _, c := range current {
		v := aclValueOf(c.AclEntry)
		same := v.equal(value)
		if (removal && same) || (superseded != nil && v.equal(*superseded)) {
			continue
		}
		held = held || same
		out = append(out, c)
	}
	if !removal && !held {
		return append(out, e), true
	}
	return out, len(out) != len(current)
}

func optEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// bindingMatches compares the targets: node, group, endpoint and cluster
// each absent in both or present and equal.
func bindingMatches(a, b dsdef.DatastoreBindingTargetStruct) bool {
	return optEqual(a.Node, b.Node) && optEqual(a.Group, b.Group) && optEqual(a.Endpoint, b.Endpoint) && optEqual(a.Cluster, b.Cluster)
}

// editBindings is an endpoint's binding list after the sync of one entry,
// and whether that differs from current: a DeletePending entry's target
// leaves the list, any other is there once (detail::ApplyBindingEdit,
// JointFabricDatastore.cpp:2589-2607 at 043d5633).
func editBindings(current []dsdef.DatastoreEndpointBindingEntryStruct, e dsdef.DatastoreEndpointBindingEntryStruct) ([]dsdef.DatastoreEndpointBindingEntryStruct, bool) {
	same := func(c dsdef.DatastoreEndpointBindingEntryStruct) bool { return bindingMatches(c.Binding, e.Binding) }
	if e.StatusEntry.State == stateDeletePending {
		out := slices.DeleteFunc(slices.Clone(current), same)
		return out, len(out) != len(current)
	}
	if slices.ContainsFunc(current, same) {
		return current, false
	}
	return append(slices.Clone(current), e), true
}
