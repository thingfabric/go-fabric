// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/server/JointFabricDatastore.cpp (connectedhomeip) — pin lifts are followed function by function.

package jointfabric

import (
	"context"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/server/JointFabricDatastore.cpp: the operations.

// The datastore's operations. The rules are connectedhomeip's
// JointFabricDatastore.cpp at 043d5633; the line numbers here are that
// commit's. Each operation checks everything it can refuse — the sync
// queues' room included — before it changes anything, then changes the
// tables under the lock and collects the syncs; the host method runs them
// before it returns, the command after it answered (see [Datastore] and
// [syncPlan]).

const (
	statePending       = dsdef.DatastoreStatePending
	stateCommitted     = dsdef.DatastoreStateCommitted
	stateDeletePending = dsdef.DatastoreStateDeletePending
	stateCommitFailed  = dsdef.DatastoreStateCommitFailed
)

// nodeIndexLocked is the node's position in NodeList, -1 for none.
func (d *Datastore) nodeIndexLocked(nodeID datatype.NodeID) int {
	return slices.IndexFunc(d.t.Nodes, func(e dsdef.DatastoreNodeInformationEntryStruct) bool { return e.NodeId == nodeID })
}

// groupIndexLocked is the group's position in GroupList, -1 for none.
func (d *Datastore) groupIndexLocked(groupID datatype.GroupID) int {
	return slices.IndexFunc(d.t.Groups, func(e dsdef.DatastoreGroupInformationEntryStruct) bool { return e.GroupId == uint64(groupID) })
}

// hasEndpointLocked is a ConstraintError for an endpoint the datastore
// does not hold.
func (d *Datastore) hasEndpointLocked(nodeID datatype.NodeID, endpointID datatype.EndpointNumber) error {
	if slices.ContainsFunc(d.t.Endpoints, func(e dsdef.DatastoreEndpointEntryStruct) bool {
		return e.NodeId == nodeID && e.EndpointId == endpointID
	}) {
		return nil
	}
	return constraintError("endpoint %d of node 0x%016X is not in the datastore", endpointID, nodeID)
}

// setNodeLocked sets the node's state. UpdateTimestamp is the time of the
// change while the node has one, else what it was; a FailureCode is
// CommitFailed's alone (SetNode, JointFabricDatastore.cpp:1715-1736).
func (d *Datastore) setNodeLocked(nodeID datatype.NodeID, state dsdef.DatastoreStateEnum, now uint32, timed bool) error {
	i := d.nodeIndexLocked(nodeID)
	if i < 0 {
		return ErrNotFound
	}
	st := &d.t.Nodes[i].CommissioningStatusEntry
	st.State = state
	if state != stateCommitFailed {
		st.FailureCode = 0
	}
	if timed {
		st.UpdateTimestamp = now
	}
	d.markLocked(dsdef.AttrNodeList)
	return nil
}

// AddPendingNode adds a node, Pending: node id 0 and a node already present
// are ConstraintErrors, then a full NodeList is refused (JointFabricDatastore.cpp:364-399).
func (d *Datastore) AddPendingNode(ctx context.Context, nodeID datatype.NodeID, name string) error {
	return d.update(ctx, func() error {
		switch {
		case nodeID == 0:
			return constraintError("node id 0")
		case d.nodeIndexLocked(nodeID) >= 0:
			return constraintError("node 0x%016X is already in the datastore", nodeID)
		case len(d.t.Nodes) >= MaxNodes:
			return ErrNoMemory
		}
		d.t.Nodes = append(d.t.Nodes, dsdef.DatastoreNodeInformationEntryStruct{NodeId: nodeID, FriendlyName: friendlyName(name), CommissioningStatusEntry: dsdef.DatastoreStatusEntryStruct{State: statePending}})
		d.markLocked(dsdef.AttrNodeList)
		return nil
	})
}

// UpdateNode renames a node; a node not present is a ConstraintError
// (JointFabricDatastore.cpp:401-413).
func (d *Datastore) UpdateNode(ctx context.Context, nodeID datatype.NodeID, name string) error {
	return d.update(ctx, func() error {
		i := d.nodeIndexLocked(nodeID)
		if i < 0 {
			return constraintError("node 0x%016X is not in the datastore", nodeID)
		}
		d.t.Nodes[i].FriendlyName = friendlyName(name)
		d.markLocked(dsdef.AttrNodeList)
		return nil
	})
}

// RemoveNode removes a node with its endpoints, memberships, bindings, key
// set entries and ACL entries: a key set changed later does not reach it.
// connectedhomeip removes the NodeList entry alone
// (JointFabricDatastore.cpp:415-449). A node not present is a ConstraintError.
func (d *Datastore) RemoveNode(ctx context.Context, nodeID datatype.NodeID) error {
	return d.update(ctx, func() error {
		i := d.nodeIndexLocked(nodeID)
		if i < 0 {
			return constraintError("node 0x%016X is not in the datastore", nodeID)
		}
		d.t.Nodes = slices.Delete(d.t.Nodes, i, i+1)
		d.markLocked(dsdef.AttrNodeList)
		d.dropNodeLocked(nodeID)
		return nil
	})
}

// copyKeySet copies a key set into its stored form: an epoch key that is
// neither null nor 16 bytes is a ConstraintError before anything changes —
// a node refuses it for good; a null key stays null, a null start time
// leaves the destination's. The multicast policy is not copied
// (CopyGroupKeySetWithOwnedSpans, JointFabricDatastore.cpp:99-121, IsValidEpochKey, :41-46).
func copyKeySet(src dsdef.DatastoreGroupKeySetStruct, dst *dsdef.DatastoreGroupKeySetStruct) error {
	for _, k := range []spec.Nullable[[]byte]{src.EpochKey0, src.EpochKey1, src.EpochKey2} {
		if !k.Null && len(k.Value) != epochKeySize {
			return constraintError("group key set %d: an epoch key of %d bytes", src.GroupKeySetId, len(k.Value))
		}
	}
	dst.GroupKeySetId, dst.GroupKeySecurityPolicy = src.GroupKeySetId, src.GroupKeySecurityPolicy
	copyKey := func(s spec.Nullable[[]byte], d *spec.Nullable[[]byte]) {
		if s.Null {
			*d = spec.Nullable[[]byte]{Null: true}
			return
		}
		*d = spec.Nullable[[]byte]{Value: slices.Clone(s.Value)}
	}
	copyKey(src.EpochKey0, &dst.EpochKey0)
	copyKey(src.EpochKey1, &dst.EpochKey1)
	copyKey(src.EpochKey2, &dst.EpochKey2)
	copyTime := func(s spec.Nullable[uint64], d *spec.Nullable[uint64]) {
		if !s.Null {
			*d = s
		}
	}
	copyTime(src.EpochStartTime0, &dst.EpochStartTime0)
	copyTime(src.EpochStartTime1, &dst.EpochStartTime1)
	copyTime(src.EpochStartTime2, &dst.EpochStartTime2)
	return nil
}

// newKeySet is a key set whose start times start null (a default
// DataModel::Nullable).
func newKeySet() dsdef.DatastoreGroupKeySetStruct {
	null := spec.Nullable[uint64]{Null: true}
	return dsdef.DatastoreGroupKeySetStruct{EpochStartTime0: null, EpochStartTime1: null, EpochStartTime2: null}
}

func (d *Datastore) keySetIndexLocked(id uint16) int {
	return slices.IndexFunc(d.t.GroupKeySets, func(k dsdef.DatastoreGroupKeySetStruct) bool { return k.GroupKeySetId == id })
}

// IsGroupKeySetEntryPresent reports whether the key set is held.
func (d *Datastore) IsGroupKeySetEntryPresent(id uint16) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.keySetIndexLocked(id) >= 0
}

// AddGroupKeySetEntry adds a key set: a duplicate, an unknown security
// policy and an epoch key of another length than 16 bytes are
// ConstraintErrors, a full list is refused (JointFabricDatastore.cpp:1739-1754).
func (d *Datastore) AddGroupKeySetEntry(ctx context.Context, ks dsdef.DatastoreGroupKeySetStruct) error {
	return d.update(ctx, func() error { return d.addKeySetLocked(ks) })
}

func (d *Datastore) addKeySetLocked(ks dsdef.DatastoreGroupKeySetStruct) error {
	if d.keySetIndexLocked(ks.GroupKeySetId) >= 0 {
		return constraintError("group key set %d is already in the datastore", ks.GroupKeySetId)
	}
	if !validSecurityPolicy(ks.GroupKeySecurityPolicy) {
		return constraintError("group key set %d: security policy %d", ks.GroupKeySetId, ks.GroupKeySecurityPolicy)
	}
	if len(d.t.GroupKeySets) >= MaxGroupKeySet {
		return ErrNoMemory
	}
	stored := newKeySet()
	if err := copyKeySet(ks, &stored); err != nil {
		return err
	}
	d.t.GroupKeySets = append(d.t.GroupKeySets, stored)
	d.markLocked(dsdef.AttrGroupKeySetList)
	return nil
}

// RemoveGroupKeySetEntry removes a key set: id 0 is a ConstraintError, one
// not held NotFound (JointFabricDatastore.cpp:1769-1784).
func (d *Datastore) RemoveGroupKeySetEntry(ctx context.Context, id uint16) error {
	return d.update(ctx, func() error {
		if id == 0 {
			return constraintError("group key set 0 is not removable")
		}
		i := d.keySetIndexLocked(id)
		if i < 0 {
			return notFoundStatus("group key set %d is not in the datastore", id)
		}
		d.t.GroupKeySets = slices.Delete(d.t.GroupKeySets, i, i+1)
		d.markLocked(dsdef.AttrGroupKeySetList)
		return nil
	})
}

// UpdateGroupKeySetEntry replaces a held key set and syncs it to every node
// with an entry of it, except where the entry is being removed. A key set
// not held is ErrNotFound; an unknown security policy or an epoch key of
// another length than 16 bytes is a ConstraintError, a full sync queue BUSY,
// and neither changes anything (JointFabricDatastore.cpp:1787-1819, :1894-1919).
func (d *Datastore) UpdateGroupKeySetEntry(ctx context.Context, ks dsdef.DatastoreGroupKeySetStruct) error {
	return d.do(ctx, func(p *syncPlan) error { return d.updateKeySetLocked(ks, p) })
}

func validSecurityPolicy(p dsdef.DatastoreGroupKeySecurityPolicyEnum) bool {
	return p == dsdef.DatastoreGroupKeySecurityPolicyTrustFirst
}

func (d *Datastore) updateKeySetLocked(ks dsdef.DatastoreGroupKeySetStruct, p *syncPlan) error {
	i := d.keySetIndexLocked(ks.GroupKeySetId)
	if i < 0 {
		return ErrNotFound
	}
	if !validSecurityPolicy(ks.GroupKeySecurityPolicy) {
		return constraintError("group key set %d: security policy %d", ks.GroupKeySetId, ks.GroupKeySecurityPolicy)
	}
	var holders []*nodeKeySetEntry
	counts := map[datatype.NodeID]int{}
	if d.sync != nil {
		for i := range d.t.NodeKeySets {
			if e := &d.t.NodeKeySets[i]; e.GroupKeySetId == ks.GroupKeySetId && !removing(e) {
				holders = append(holders, e)
				counts[e.NodeId]++
			}
		}
	}
	if err := d.roomForLocked(counts); err != nil {
		return err
	}
	if err := copyKeySet(ks, &d.t.GroupKeySets[i]); err != nil {
		return err
	}
	d.markLocked(dsdef.AttrGroupKeySetList)
	for _, e := range holders {
		requestSync(e, d.nextRevLocked())
		d.markLocked(dsdef.AttrNodeKeySetList)
		p.add(e.NodeId, d.keySetSync(e.NodeId, e.GroupKeySetId))
	}
	return nil
}

// AddAdmin adds an administrator: a duplicate is a ConstraintError, a full
// list is refused (JointFabricDatastore.cpp:1822-1837).
func (d *Datastore) AddAdmin(ctx context.Context, a dsdef.DatastoreAdministratorInformationEntryStruct) error {
	return d.update(ctx, func() error {
		if slices.ContainsFunc(d.t.Admins, func(e dsdef.DatastoreAdministratorInformationEntryStruct) bool { return e.NodeId == a.NodeId }) {
			return constraintError("administrator 0x%016X is already in the datastore", a.NodeId)
		}
		if len(d.t.Admins) >= MaxAdminNodes {
			return ErrNoMemory
		}
		a.Icac = slices.Clone(a.Icac)
		d.t.Admins = append(d.t.Admins, a)
		d.markLocked(dsdef.AttrAdminList)
		return nil
	})
}

// UpdateAdmin changes an administrator's friendly name and ICAC, each when
// given; one not held is ErrNotFound (JointFabricDatastore.cpp:1852-1877).
func (d *Datastore) UpdateAdmin(ctx context.Context, nodeID datatype.NodeID, name *string, icac *[]byte) error {
	return d.update(ctx, func() error {
		i := slices.IndexFunc(d.t.Admins, func(e dsdef.DatastoreAdministratorInformationEntryStruct) bool { return e.NodeId == nodeID })
		if i < 0 {
			return ErrNotFound
		}
		if name != nil {
			d.t.Admins[i].FriendlyName = *name
		}
		if icac != nil {
			d.t.Admins[i].Icac = slices.Clone(*icac)
		}
		d.markLocked(dsdef.AttrAdminList)
		return nil
	})
}

// RemoveAdmin removes an administrator; one not held is ErrNotFound
// (JointFabricDatastore.cpp:1879-1892).
func (d *Datastore) RemoveAdmin(ctx context.Context, nodeID datatype.NodeID) error {
	return d.update(ctx, func() error {
		i := slices.IndexFunc(d.t.Admins, func(e dsdef.DatastoreAdministratorInformationEntryStruct) bool { return e.NodeId == nodeID })
		if i < 0 {
			return ErrNotFound
		}
		d.t.Admins = slices.Delete(d.t.Admins, i, i+1)
		d.markLocked(dsdef.AttrAdminList)
		return nil
	})
}

// validPrivilege is a privilege of the enum; UpdateGroup takes another for
// none given (JointFabricDatastore.cpp:1991-2018).
func (d *Datastore) validPrivilege(p dsdef.DatastoreAccessControlEntryPrivilegeEnum) bool {
	return slices.ContainsFunc(dsdef.DatastoreAccessControlEntryPrivilegeEnumDef(d.profile).Values, func(v spec.EnumValue) bool { return v.Value == uint64(p) })
}

func reservedCAT(cat spec.Nullable[uint16]) bool {
	v := uint16(0)
	if !cat.Null {
		v = cat.Value
	}
	return v == AdminCATIdentifier || v == AnchorCATIdentifier
}

// maxCATVersion is the highest GroupCATVersion AddGroup takes.
const maxCATVersion = 0xFFFE

// assignableCAT is a CAT a command may give a group: null, or any but 0 and
// the administrator and anchor CATs (IsAssignableGroupCat, JointFabricDatastore.cpp:66-70).
func assignableCAT(cat spec.Nullable[uint16]) bool {
	return cat.Null || (cat.Value != 0 && !reservedCAT(cat))
}

// AddGroup adds a group: a group id already held, or the administrator or
// anchor CAT, is a ConstraintError; a GroupList at MaxGroups is refused
// (ErrNoMemory), as the datastore's other lists are — the module's bound.
// CAT 0, a CAT version of 0 and one over 65534 are ConstraintErrors too
// (JointFabricDatastore.cpp:1941-1966).
func (d *Datastore) AddGroup(ctx context.Context, req dsdef.AddGroupRequest) error {
	return d.update(ctx, func() error { return d.addGroupLocked(req, true) })
}

// ForceAddGroup adds a group of any CAT: the administrator application's
// own groups have the CATs AddGroup reserves (JointFabricDatastore.cpp:1969-1988; the administrator application calls it as it sets the
// datastore up, examples/jf-admin-app/jfa-common/src/JFAManagerBase.cpp:405-468).
func (d *Datastore) ForceAddGroup(ctx context.Context, req dsdef.AddGroupRequest) error {
	return d.update(ctx, func() error { return d.addGroupLocked(req, false) })
}

func (d *Datastore) addGroupLocked(req dsdef.AddGroupRequest, checkCAT bool) error {
	if d.groupIndexLocked(req.GroupId) >= 0 {
		return constraintError("group %d is already in the datastore", req.GroupId)
	}
	if checkCAT && !assignableCAT(req.GroupCat) {
		return constraintError("group %d: CAT 0x%04X is not assignable", req.GroupId, req.GroupCat.Value)
	}
	if v := req.GroupCatVersion; checkCAT && !v.Null && (v.Value == 0 || v.Value > maxCATVersion) {
		return constraintError("group %d: CAT version %d", req.GroupId, v.Value)
	}
	if len(d.t.Groups) >= MaxGroups {
		return ErrNoMemory
	}
	d.t.Groups = append(d.t.Groups, dsdef.DatastoreGroupInformationEntryStruct{
		GroupId: uint64(req.GroupId), FriendlyName: req.FriendlyName, GroupKeySetId: req.GroupKeySetId,
		GroupCat: req.GroupCat, GroupCatVersion: req.GroupCatVersion, GroupPermission: req.GroupPermission,
	})
	d.markLocked(dsdef.AttrGroupList)
	return nil
}

// UpdateGroup changes a group's fields that are not null and brings the
// change to the nodes: a new friendly name syncs every membership of the
// group; a new key set gives each member an entry of it and removes the old
// one's; a changed CAT or CAT version rewrites the group's CAT subjects in
// the ACL entries, and a changed permission gives those entries the new
// privilege.
//
// A group not held, one of the administrator or anchor CAT, and a change
// that would leave the group with a CAT or version it cannot have are
// ConstraintErrors. A node's ACL without room for the entries the change
// splits is RESOURCE_EXHAUSTED, a full sync queue BUSY. A refused update
// changes nothing (JointFabricDatastore.cpp:1991-2293).
func (d *Datastore) UpdateGroup(ctx context.Context, req dsdef.UpdateGroupRequest) error {
	return d.do(ctx, func(p *syncPlan) error { return d.updateGroupLocked(req, p) })
}

func (d *Datastore) updateGroupLocked(req dsdef.UpdateGroupRequest, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	gi := d.groupIndexLocked(req.GroupId)
	if gi < 0 {
		return constraintError("group %d is not in the datastore", req.GroupId)
	}
	g := &d.t.Groups[gi]
	acls, err := d.planGroupACLs(*g, req, d.t.ACLs)
	if err != nil {
		return err
	}
	keySetChanged := !req.GroupKeySetId.Null && !nullEqual(g.GroupKeySetId, req.GroupKeySetId)
	renamed := !req.FriendlyName.Null && g.FriendlyName != req.FriendlyName.Value
	if err := d.groupUpdateRoomLocked(req.GroupId, renamed, keySetChanged, acls); err != nil {
		return err
	}
	if keySetChanged {
		if err := d.nodeKeySetRoomLocked(req.GroupId, req.GroupKeySetId.Value); err != nil {
			return err
		}
	}

	ids := d.listIDsLocked()
	if ids.free() < acls.splits {
		return errNoListID
	}

	d.markLocked(dsdef.AttrGroupList)
	if renamed {
		g.FriendlyName = req.FriendlyName.Value
		for i := range d.t.EndpointGroupIDs {
			if e := &d.t.EndpointGroupIDs[i]; e.GroupId == req.GroupId && !removing(e) {
				requestSync(e, d.nextRevLocked())
				d.markLocked(dsdef.AttrEndpointGroupIdList)
				p.add(e.NodeId, d.groupSync(e.NodeId, e.EndpointId, e.GroupId, nil))
			}
		}
	}
	if keySetChanged {
		// The members have the new key set before they lose the old one.
		d.addNodeKeySetEntryLocked(req.GroupId, req.GroupKeySetId.Value, p)
		if !g.GroupKeySetId.Null {
			d.removeNodeKeySetEntryLocked(req.GroupId, g.GroupKeySetId.Value, p)
		}
		g.GroupKeySetId = req.GroupKeySetId
	}
	g.GroupCat, g.GroupCatVersion, g.GroupPermission = acls.cat, acls.version, acls.permission
	for _, c := range acls.changes {
		if err := d.applyGroupACLLocked(c, ids, p); err != nil {
			return err
		}
	}
	return nil
}

// groupUpdateRoomLocked is BUSY when the update's syncs do not fit their
// nodes' queues. A replaced key set counts two syncs for each member, the new
// set's and the old one's, at least what it queues (JointFabricDatastore.cpp:2104-2130).
func (d *Datastore) groupUpdateRoomLocked(groupID datatype.GroupID, renamed, keySetChanged bool, acls groupACLs) error {
	counts := map[datatype.NodeID]int{}
	if renamed {
		for i := range d.t.EndpointGroupIDs {
			if e := &d.t.EndpointGroupIDs[i]; e.GroupId == groupID {
				counts[e.NodeId]++
			}
		}
	}
	if keySetChanged {
		for _, n := range d.groupMembersLocked(groupID) {
			counts[n] += 2
		}
	}
	for _, c := range acls.changes {
		counts[c.node]++
		if c.split != nil {
			counts[c.node]++
		}
	}
	return d.roomForLocked(counts)
}

// groupACLs is what an UpdateGroup makes of the group's CAT, version and
// permission, and of the ACL entries that name the group.
type groupACLs struct {
	cat, version spec.Nullable[uint16]
	permission   dsdef.DatastoreAccessControlEntryPrivilegeEnum
	changes      []groupACLChange
	splits       int // the changes that add an entry
}

// groupACLChange is one ACL entry's new value; split is the entry the
// group's subjects move to when the others keep their privilege.
type groupACLChange struct {
	node   datatype.NodeID
	listID uint16
	value  aclValue
	split  *aclValue
}

// planGroupACLs works the update out without changing anything (JointFabricDatastore.cpp:1999-2102).
func (d *Datastore) planGroupACLs(g dsdef.DatastoreGroupInformationEntryStruct, req dsdef.UpdateGroupRequest, acls []aclEntry) (groupACLs, error) {
	plan, err := d.groupAfter(g, req)
	if err != nil {
		return plan, err
	}
	// catChanged is a CAT to write into the entries, not one without a
	// version yet.
	catChanged := !plan.cat.Null && !plan.version.Null && (!nullEqual(plan.cat, g.GroupCat) || !nullEqual(plan.version, g.GroupCatVersion))
	if catChanged && plan.version.Value == 0 { // ForceAddGroup stores any version
		return plan, constraintError("group %d: the stored CAT version is 0", req.GroupId)
	}
	if !catChanged && plan.permission == g.GroupPermission {
		return plan, nil
	}
	after := map[datatype.NodeID]int{}
	for i := range acls {
		after[acls[i].NodeID]++
		if c, ok := plan.changeOf(&acls[i], req.GroupId, g, catChanged); ok {
			plan.changes = append(plan.changes, c)
			if c.split != nil {
				after[c.node]++
				plan.splits++
			}
		}
	}
	for _, c := range plan.changes {
		if c.split != nil && after[c.node] > MaxACLs {
			return plan, spec.Errorf(contract.StatusResourceExhausted, "JointFabricDatastore: NodeACLList would hold %d entries of node 0x%016X", after[c.node], c.node)
		}
	}
	return plan, nil
}

// groupAfter is the group's CAT, version and permission after the update,
// or the ConstraintError of one it cannot have.
func (d *Datastore) groupAfter(g dsdef.DatastoreGroupInformationEntryStruct, req dsdef.UpdateGroupRequest) (groupACLs, error) {
	after := groupACLs{cat: g.GroupCat, version: g.GroupCatVersion, permission: g.GroupPermission}
	if reservedCAT(g.GroupCat) {
		return after, constraintError("group %d: the administrator and anchor CATs are reserved", req.GroupId)
	}
	if !assignableCAT(req.GroupCat) {
		return after, constraintError("group %d: CAT 0x%04X is not assignable", req.GroupId, req.GroupCat.Value)
	}
	if !req.GroupCatVersion.Null && req.GroupCatVersion.Value == 0 {
		return after, constraintError("group %d: CAT version 0", req.GroupId)
	}
	if !req.GroupCat.Null {
		after.cat = req.GroupCat
	}
	if !req.GroupCatVersion.Null {
		after.version = req.GroupCatVersion
	}
	if !req.GroupPermission.Null && d.validPrivilege(req.GroupPermission.Value) {
		after.permission = req.GroupPermission.Value
	}
	return after, nil
}

// changeOf is what the update makes of an ACL entry, false for nothing. An
// entry names the group by its group id in a Group entry, in a CASE
// entry by its CAT, whichever the version. An entry on its way out is left alone: its value
// is what finds it on the node (JointFabricDatastore.cpp:2037-2090).
func (p groupACLs) changeOf(a *aclEntry, group datatype.GroupID, before dsdef.DatastoreGroupInformationEntryStruct, catChanged bool) (groupACLChange, bool) {
	if removing(a) {
		return groupACLChange{}, false
	}
	rewrite := catChanged && a.AuthMode == dsdef.DatastoreAccessControlEntryAuthModeCase
	regrant := p.permission != before.GroupPermission && a.Privilege != p.permission
	var subjects, groups, others []uint64
	for _, s := range a.Subjects {
		if namesGroup(a.AuthMode, s, group, before.GroupCat) {
			if rewrite {
				s = catSubject(p.cat.Value, p.version.Value)
			}
			groups = append(groups, s)
		} else {
			others = append(others, s)
		}
		subjects = append(subjects, s)
	}
	if len(groups) == 0 || (!rewrite && !regrant) {
		return groupACLChange{}, false
	}
	value := func(privilege dsdef.DatastoreAccessControlEntryPrivilegeEnum, subjects []uint64) aclValue {
		return aclValue{Privilege: privilege, AuthMode: a.AuthMode, Subjects: withoutRepeats(subjects), Targets: slices.Clone(a.Targets)}
	}
	c := groupACLChange{node: a.NodeID, listID: a.ListID}
	switch {
	case !regrant:
		c.value = value(a.Privilege, subjects)
	case len(others) == 0:
		c.value = value(p.permission, subjects)
	default:
		c.value, c.split = value(a.Privilege, others), new(value(p.permission, groups))
	}
	return c, true
}

// withoutRepeats keeps the first of each subject: two versions of one CAT
// become the same subject.
func withoutRepeats(subjects []uint64) []uint64 {
	var out []uint64
	for _, s := range subjects {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// applyGroupACLLocked gives an ACL entry its new value and queues its sync;
// a split-off entry follows it: between the two writes the node grants less,
// not more.
func (d *Datastore) applyGroupACLLocked(c groupACLChange, ids *listIDs, p *syncPlan) error {
	a := find(d.t.ACLs, aclAt(c.node, c.listID))
	if a.Superseded == nil {
		// The node has the committed value until an update reaches it,
		// however many updates follow each other.
		a.Superseded = new(a.aclValue)
	}
	a.aclValue = c.value
	requestSync(a, d.nextRevLocked())
	d.markLocked(dsdef.AttrNodeAclList)
	p.add(c.node, d.aclSync(c.node, c.listID))
	if c.split != nil {
		id, err := ids.take()
		if err != nil {
			return err
		}
		d.t.ACLs = append(d.t.ACLs, aclEntry{NodeID: c.node, ListID: id, aclValue: *c.split, StatusEntry: dsdef.DatastoreStatusEntryStruct{State: statePending}})
		p.add(c.node, d.aclSync(c.node, id))
	}
	return nil
}

// catSubjects is the subject range of the CASE Authenticated Tags: the
// CAT identifier and its version are the subject's low 32 bits.
const catSubjects uint64 = 0xFFFFFFFD_0000_0000

func catSubject(cat, version uint16) uint64 {
	return catSubjects | uint64(cat)<<16 | uint64(version)
}

// namesGroup reports whether a subject is the group: its id in a Group
// entry, its CAT in a CASE entry.
func namesGroup(mode dsdef.DatastoreAccessControlEntryAuthModeEnum, subject uint64, group datatype.GroupID, cat spec.Nullable[uint16]) bool {
	if mode == dsdef.DatastoreAccessControlEntryAuthModeGroup {
		return subject == uint64(group)
	}
	return mode == dsdef.DatastoreAccessControlEntryAuthModeCase && !cat.Null && subject>>16 == catSubjects>>16|uint64(cat.Value)
}

func nullEqual[T comparable](a, b spec.Nullable[T]) bool {
	if a.Null || b.Null {
		return a.Null == b.Null
	}
	return a.Value == b.Value
}

// RemoveGroup removes a group: one not held, or of the administrator or
// anchor CAT, is a ConstraintError (JointFabricDatastore.cpp:2296-2317).
func (d *Datastore) RemoveGroup(ctx context.Context, groupID datatype.GroupID) error {
	return d.update(ctx, func() error {
		i := d.groupIndexLocked(groupID)
		if i < 0 {
			return constraintError("group %d is not in the datastore", groupID)
		}
		if reservedCAT(d.t.Groups[i].GroupCat) {
			return constraintError("group %d: the administrator and anchor CATs are reserved", groupID)
		}
		d.t.Groups = slices.Delete(d.t.Groups, i, i+1)
		d.markLocked(dsdef.AttrGroupList)
		return nil
	})
}

// UpdateEndpointForNode renames a node's endpoint; one not held is a
// ConstraintError (JointFabricDatastore.cpp:2341-2353).
func (d *Datastore) UpdateEndpointForNode(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, name string) error {
	return d.update(ctx, func() error {
		i := slices.IndexFunc(d.t.Endpoints, func(e dsdef.DatastoreEndpointEntryStruct) bool {
			return e.NodeId == nodeID && e.EndpointId == endpointID
		})
		if i < 0 {
			return constraintError("endpoint %d of node 0x%016X is not in the datastore", endpointID, nodeID)
		}
		d.t.Endpoints[i].FriendlyName = name
		d.markLocked(dsdef.AttrNodeEndpointList)
		return nil
	})
}

// AddGroupIDToEndpointForNode makes a node's endpoint a member of a group,
// Pending until the node has it: an endpoint or group not held is a
// ConstraintError, a node with maxMembershipsPerNode is refused, a full sync
// queue BUSY. A
// membership held succeeds unchanged; one being removed is added again.
// The group's key set goes to the node first when it lacks it or is losing
// it (JointFabricDatastore.cpp:2370-2452).
func (d *Datastore) AddGroupIDToEndpointForNode(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, groupID datatype.GroupID) error {
	return d.do(ctx, func(p *syncPlan) error { return d.addGroupIDToEndpointLocked(nodeID, endpointID, groupID, p) })
}

func (d *Datastore) addGroupIDToEndpointLocked(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, groupID datatype.GroupID, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if err := d.hasEndpointLocked(nodeID, endpointID); err != nil {
		return err
	}
	gi := d.groupIndexLocked(groupID)
	if gi < 0 {
		return constraintError("group %d is not in the datastore", groupID)
	}
	at := groupAt(nodeID, endpointID, groupID)
	held := find(d.t.EndpointGroupIDs, at)
	if held != nil && !removing(held) {
		return nil
	}
	if held == nil && entriesOf(d.t.EndpointGroupIDs, nodeID) >= maxMembershipsPerNode {
		return ErrNoMemory
	}
	var needs *uint16 // the key set the node gets with the membership
	if ks := d.t.Groups[gi].GroupKeySetId; !ks.Null {
		e := find(d.t.NodeKeySets, keySetAt(nodeID, ks.Value))
		if e == nil && len(d.t.NodeKeySets) >= maxNodeKeySets {
			return fmt.Errorf("%w: NodeKeySetList is full", ErrNoMemory)
		}
		if e == nil || removing(e) {
			needs = new(ks.Value)
		}
	}
	syncs := 1
	if needs != nil {
		syncs++
	}
	if err := d.roomLocked(nodeID, syncs); err != nil {
		return err
	}
	if needs != nil {
		d.addKeySetToNodeLocked(nodeID, *needs, p)
	}
	if held != nil {
		requestSync(held, d.nextRevLocked())
	} else {
		var e groupEntry
		e.NodeId, e.EndpointId, e.GroupId, e.StatusEntry.State = nodeID, endpointID, groupID, statePending
		d.t.EndpointGroupIDs = append(d.t.EndpointGroupIDs, e)
	}
	drop(&d.t.GroupTombstones, at)
	d.markLocked(dsdef.AttrEndpointGroupIdList)
	p.add(nodeID, d.groupSync(nodeID, endpointID, groupID, needs))
	return nil
}

// addKeySetToNodeLocked gives the node a Pending entry of the key set, or
// ends the removal of the one it has, and queues its sync.
func (d *Datastore) addKeySetToNodeLocked(nodeID datatype.NodeID, ks uint16, p *syncPlan) {
	at := keySetAt(nodeID, ks)
	if held := find(d.t.NodeKeySets, at); held != nil {
		requestSync(held, d.nextRevLocked())
	} else {
		var e nodeKeySetEntry
		e.NodeId, e.GroupKeySetId, e.StatusEntry.State = nodeID, ks, statePending
		d.t.NodeKeySets = append(d.t.NodeKeySets, e)
	}
	drop(&d.t.NodeKeySetTombstones, at)
	d.markLocked(dsdef.AttrNodeKeySetList)
	p.add(nodeID, d.keySetSync(nodeID, ks))
}

// RemoveGroupIDFromEndpointForNode ends a node's endpoint's membership and
// takes the group's key set from the node after it, unless another of the
// node's memberships uses it: both entries go DeletePending and are erased
// once the node lost them. connectedhomeip takes the key set in every case
// (src/app/server/JointFabricDatastore.cpp:2466-2481 at 043d5633). An endpoint not
// held is a ConstraintError, a membership not held NotFound, a full sync
// queue BUSY (JointFabricDatastore.cpp:2454-2501).
func (d *Datastore) RemoveGroupIDFromEndpointForNode(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, groupID datatype.GroupID) error {
	return d.do(ctx, func(p *syncPlan) error { return d.removeGroupIDFromEndpointLocked(nodeID, endpointID, groupID, p) })
}

func (d *Datastore) removeGroupIDFromEndpointLocked(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, groupID datatype.GroupID, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if err := d.hasEndpointLocked(nodeID, endpointID); err != nil {
		return err
	}
	held := find(d.t.EndpointGroupIDs, groupAt(nodeID, endpointID, groupID))
	if held == nil {
		return notFoundStatus("group %d is not on endpoint %d of node 0x%016X", groupID, endpointID, nodeID)
	}
	var keySet *nodeKeySetEntry
	if gi := d.groupIndexLocked(groupID); gi >= 0 && !d.t.Groups[gi].GroupKeySetId.Null {
		ks := d.t.Groups[gi].GroupKeySetId.Value
		if !d.keySetUsedLocked(nodeID, ks, func(e *groupEntry) bool { return e != held }) {
			keySet = find(d.t.NodeKeySets, keySetAt(nodeID, ks))
		}
	}
	syncs := 1
	if keySet != nil {
		syncs++
	}
	if err := d.roomLocked(nodeID, syncs); err != nil {
		return err
	}
	requestRemoval(held)
	d.markLocked(dsdef.AttrEndpointGroupIdList)
	p.add(nodeID, d.groupSync(nodeID, endpointID, groupID, nil))
	if keySet != nil {
		requestRemoval(keySet)
		d.markLocked(dsdef.AttrNodeKeySetList)
		p.add(nodeID, d.keySetSync(nodeID, keySet.GroupKeySetId))
	}
	return nil
}

// keySetUsedLocked reports whether a membership of the node among those
// other matches, none on its way out, is of a group with the key set.
func (d *Datastore) keySetUsedLocked(node datatype.NodeID, ks uint16, other func(*groupEntry) bool) bool {
	return find(d.t.EndpointGroupIDs, func(e *groupEntry) bool {
		if e.NodeId != node || removing(e) || !other(e) {
			return false
		}
		gi := d.groupIndexLocked(e.GroupId)
		return gi >= 0 && nullEqual(d.t.Groups[gi].GroupKeySetId, spec.ValueOf(ks))
	}) != nil
}

// listIDs gives out list ids: one above the highest a binding or an ACL
// entry holds (JointFabricDatastore.cpp:2504-2525). Behind 0xFFFF it is the
// lowest id nothing holds, where connectedhomeip's wraps to 0, which an entry
// may hold.
type listIDs struct {
	held map[uint16]struct{}
	next int
}

// errNoListID is a new entry while every list id is held. The bounds of a
// node leave an id for each entry of MaxNodes nodes.
var errNoListID = fmt.Errorf("%w: every list id is held", ErrNoMemory)

func (d *Datastore) listIDsLocked() *listIDs {
	ids := &listIDs{held: make(map[uint16]struct{}, len(d.t.Bindings)+len(d.t.ACLs))}
	for i := range d.t.Bindings {
		ids.hold(d.t.Bindings[i].ListId)
	}
	for i := range d.t.ACLs {
		ids.hold(d.t.ACLs[i].ListID)
	}
	return ids
}

func (l *listIDs) hold(id uint16) {
	l.held[id] = struct{}{}
	l.next = max(l.next, int(id)+1)
}

func (l *listIDs) free() int { return listIDCount - len(l.held) }

func (l *listIDs) take() (uint16, error) {
	if l.free() == 0 {
		return 0, errNoListID
	}
	if l.next < listIDCount {
		id := uint16(l.next) //nolint:gosec // below listIDCount
		l.hold(id)
		return id, nil
	}
	var id uint16
	for {
		if _, held := l.held[id]; !held {
			l.hold(id)
			return id, nil
		}
		id++
	}
}

// AddBindingToEndpointForNode adds a binding to a node's endpoint, Pending
// with a new list id until the node has it: an endpoint not held is a
// ConstraintError, a node with maxBindingsPerNode is
// refused, a full sync queue BUSY. A binding of the same target succeeds
// unchanged; one being removed is added again (JointFabricDatastore.cpp:2619-2670).
func (d *Datastore) AddBindingToEndpointForNode(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, binding dsdef.DatastoreBindingTargetStruct) error {
	return d.do(ctx, func(p *syncPlan) error { return d.addBindingLocked(nodeID, endpointID, binding, p) })
}

func (d *Datastore) addBindingLocked(nodeID datatype.NodeID, endpointID datatype.EndpointNumber, binding dsdef.DatastoreBindingTargetStruct, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if err := d.hasEndpointLocked(nodeID, endpointID); err != nil {
		return err
	}
	with := bindingWith(nodeID, endpointID, binding)
	held := find(d.t.Bindings, with)
	if held != nil && !removing(held) {
		return nil
	}
	if err := d.roomLocked(nodeID, 1); err != nil {
		return err
	}
	var listID uint16
	if held != nil {
		listID = held.ListId
		requestSync(held, d.nextRevLocked())
	} else {
		if entriesOf(d.t.Bindings, nodeID) >= maxBindingsPerNode {
			return ErrNoMemory
		}
		var err error
		if listID, err = d.listIDsLocked().take(); err != nil {
			return err
		}
		var e bindingEntry
		e.NodeId, e.EndpointId, e.ListId, e.Binding, e.StatusEntry.State = nodeID, endpointID, listID, binding.Clone(), statePending
		d.t.Bindings = append(d.t.Bindings, e)
	}
	drop(&d.t.BindingTombstones, with)
	d.markLocked(dsdef.AttrEndpointBindingList)
	p.add(nodeID, d.bindingSync(nodeID, endpointID, listID))
	return nil
}

// RemoveBindingFromEndpointForNode removes a node's endpoint's binding: it
// goes DeletePending and is erased once the node lost it
// (JointFabricDatastore.cpp:2673-2692). An endpoint not held is a
// ConstraintError, a binding not held ErrNotFound, a full sync queue BUSY.
func (d *Datastore) RemoveBindingFromEndpointForNode(ctx context.Context, listID uint16, nodeID datatype.NodeID, endpointID datatype.EndpointNumber) error {
	return d.do(ctx, func(p *syncPlan) error { return d.removeBindingLocked(listID, nodeID, endpointID, p) })
}

func (d *Datastore) removeBindingLocked(listID uint16, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if err := d.hasEndpointLocked(nodeID, endpointID); err != nil {
		return err
	}
	held := find(d.t.Bindings, bindingAt(nodeID, endpointID, listID))
	if held == nil {
		return ErrNotFound
	}
	if err := d.roomLocked(nodeID, 1); err != nil {
		return err
	}
	requestRemoval(held)
	d.markLocked(dsdef.AttrEndpointBindingList)
	p.add(nodeID, d.bindingSync(nodeID, endpointID, listID))
	return nil
}

// AddACLToNode adds an ACL entry to a node, Pending with a new list id
// until the node has it: a node not held is a ConstraintError, one with
// MaxACLs is refused, a full sync queue BUSY. An entry of the same value — subjects
// and targets in any order, as the node matches it — succeeds unchanged;
// one being removed is added again (JointFabricDatastore.cpp:3107-3187).
func (d *Datastore) AddACLToNode(ctx context.Context, nodeID datatype.NodeID, entry dsdef.DatastoreAccessControlEntryStruct) error {
	return d.do(ctx, func(p *syncPlan) error { return d.addACLLocked(nodeID, entry, p) })
}

func (d *Datastore) addACLLocked(nodeID datatype.NodeID, entry dsdef.DatastoreAccessControlEntryStruct, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if d.nodeIndexLocked(nodeID) < 0 {
		return constraintError("node 0x%016X is not in the datastore", nodeID)
	}
	value := aclValueOf(entry)
	held := find(d.t.ACLs, func(e *aclEntry) bool { return e.NodeID == nodeID && e.equal(value) })
	if held != nil && !removing(held) {
		return nil
	}
	if err := d.roomLocked(nodeID, 1); err != nil {
		return err
	}
	var listID uint16
	if held != nil {
		listID = held.ListID
		requestSync(held, d.nextRevLocked())
	} else {
		if entriesOf(d.t.ACLs, nodeID) >= MaxACLs {
			return ErrNoMemory
		}
		var err error
		if listID, err = d.listIDsLocked().take(); err != nil {
			return err
		}
		d.t.ACLs = append(d.t.ACLs, aclEntry{NodeID: nodeID, ListID: listID, aclValue: value, StatusEntry: dsdef.DatastoreStatusEntryStruct{State: statePending}})
	}
	drop(&d.t.ACLTombstones, func(t *aclEntry) bool { return t.NodeID == nodeID && t.stands(value) })
	d.markLocked(dsdef.AttrNodeAclList)
	p.add(nodeID, d.aclSync(nodeID, listID))
	return nil
}

// stands reports whether v is the entry's value or the one it supersedes.
func (e *aclEntry) stands(v aclValue) bool {
	return e.equal(v) || (e.Superseded != nil && e.Superseded.equal(v))
}

// RemoveACLFromNode removes a node's ACL entry: it goes DeletePending and is
// erased once the node lost it (JointFabricDatastore.cpp:3189-3206). A node
// not held is a ConstraintError, an entry not held ErrNotFound, a full sync
// queue BUSY.
func (d *Datastore) RemoveACLFromNode(ctx context.Context, listID uint16, nodeID datatype.NodeID) error {
	return d.do(ctx, func(p *syncPlan) error { return d.removeACLLocked(listID, nodeID, p) })
}

func (d *Datastore) removeACLLocked(listID uint16, nodeID datatype.NodeID, p *syncPlan) error {
	if d.sync == nil {
		return ErrNoSync
	}
	if d.nodeIndexLocked(nodeID) < 0 {
		return constraintError("node 0x%016X is not in the datastore", nodeID)
	}
	held := find(d.t.ACLs, aclAt(nodeID, listID))
	if held == nil {
		return ErrNotFound
	}
	if err := d.roomLocked(nodeID, 1); err != nil {
		return err
	}
	requestRemoval(held)
	d.markLocked(dsdef.AttrNodeAclList)
	p.add(nodeID, d.aclSync(nodeID, listID))
	return nil
}

// groupMembersLocked are the nodes of the group's memberships, ascending
// (connectedhomeip leaves the order open, JointFabricDatastore.cpp:3223-3234).
func (d *Datastore) groupMembersLocked(groupID datatype.GroupID) []datatype.NodeID {
	var nodes []datatype.NodeID
	for _, e := range d.t.EndpointGroupIDs {
		if e.GroupId == groupID && !slices.Contains(nodes, e.NodeId) {
			nodes = append(nodes, e.NodeId)
		}
	}
	slices.Sort(nodes)
	return nodes
}

// nodeKeySetRoomLocked reports ErrNoMemory when giving each member of the
// group without one a key set entry of ks would take NodeKeySetList past
// maxNodeKeySets.
func (d *Datastore) nodeKeySetRoomLocked(groupID datatype.GroupID, ks uint16) error {
	n := len(d.t.NodeKeySets)
	for _, nodeID := range d.groupMembersLocked(groupID) {
		if find(d.t.NodeKeySets, keySetAt(nodeID, ks)) == nil {
			n++
		}
	}
	if n > maxNodeKeySets {
		return fmt.Errorf("%w: NodeKeySetList would hold %d entries", ErrNoMemory, n)
	}
	return nil
}

// addNodeKeySetEntryLocked gives each member of the group the key set,
// except one that has it and is not losing it (JointFabricDatastore.cpp:3236-3270).
func (d *Datastore) addNodeKeySetEntryLocked(groupID datatype.GroupID, ks uint16, p *syncPlan) {
	for _, nodeID := range d.groupMembersLocked(groupID) {
		if held := find(d.t.NodeKeySets, keySetAt(nodeID, ks)); held == nil || removing(held) {
			d.addKeySetToNodeLocked(nodeID, ks, p)
		}
	}
}

// removeNodeKeySetEntryLocked takes the key set from every member of the
// group that has it (JointFabricDatastore.cpp:3272-3289) and has no membership of another group with
// it, which connectedhomeip leaves to the caller
// (src/app/server/JointFabricDatastore.cpp:3274 at 043d5633).
func (d *Datastore) removeNodeKeySetEntryLocked(groupID datatype.GroupID, ks uint16, p *syncPlan) {
	for _, nodeID := range d.groupMembersLocked(groupID) {
		held := find(d.t.NodeKeySets, keySetAt(nodeID, ks))
		if held == nil || d.keySetUsedLocked(nodeID, ks, func(e *groupEntry) bool { return e.GroupId != groupID }) {
			continue
		}
		requestRemoval(held)
		d.markLocked(dsdef.AttrNodeKeySetList)
		p.add(nodeID, d.keySetSync(nodeID, ks))
	}
}

// ForceAddNodeKeySetEntry adds a Committed key set entry for a node — the
// administrator's own (JointFabricDatastore.cpp:3319-3328).
func (d *Datastore) ForceAddNodeKeySetEntry(ctx context.Context, ks uint16, nodeID datatype.NodeID) error {
	return d.update(ctx, func() error {
		var e nodeKeySetEntry
		e.NodeId, e.GroupKeySetId, e.StatusEntry.State = nodeID, ks, stateCommitted
		d.t.NodeKeySets = append(d.t.NodeKeySets, e)
		d.markLocked(dsdef.AttrNodeKeySetList)
		return nil
	})
}

// addEndpointEntry adds a node's endpoint (TestAddEndpointEntry,
// JointFabricDatastore.cpp:3307-3317); the refresh adds them otherwise.
func (d *Datastore) addEndpointEntry(ctx context.Context, endpointID datatype.EndpointNumber, nodeID datatype.NodeID, name string) {
	_ = d.update(ctx, func() error {
		d.t.Endpoints = append(d.t.Endpoints, dsdef.DatastoreEndpointEntryStruct{EndpointId: endpointID, NodeId: nodeID, FriendlyName: name})
		d.markLocked(dsdef.AttrNodeEndpointList)
		return nil
	})
}

// commandError is the status a command answers for an operation's error:
// an IM status as it is, any other FAILURE (ClusterStatusCode(CHIP_ERROR),
// src/protocols/interaction_model/StatusCode.cpp:41-63; joint-fabric-datastore-server.cpp:309-312 and
// the like).
func commandError(err error) error {
	if err == nil {
		return nil
	}
	if specserver.CarriesStatus(err) { // a host's contract.StatusError or an im.StatusCodeError
		return err
	}
	return spec.Errorf(contract.StatusFailure, "JointFabricDatastore: %w", err)
}
