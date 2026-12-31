// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jointfabric

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/server/JointFabricDatastore.cpp: the refresh of a node.
//
// The line numbers in this file are that file's at 043d5633.

// rootEndpoint is the node's root endpoint (kRootEndpointId).
const rootEndpoint datatype.EndpointNumber = 0

// refresh is one RefreshNode while it runs. It has the node's turn, so no
// queued sync reaches the node meanwhile; the commands go on changing the
// tables, and their syncs wait behind it.
type refresh struct {
	node datatype.NodeID
	turn *turn
	// failed are the steps that failed without ending the refresh: the node
	// is not Committed then.
	failed []error
	// retries are the turns of entries a refused whole-list write is not
	// to blame on; they run once the refresh ended.
	retries []*turn
	// groups are the memberships whose key set the node gets first.
	groups []nodeSync
}

// RefreshNode reconciles a node's lists with what the node holds, through
// the [dsdef.DatastoreSync]. The node goes Pending. Its endpoints are
// fetched and taken over; each endpoint's groups and bindings, then the
// node's key sets and ACL are fetched and merged: an entry the node has and
// the datastore does not is taken over as Committed, one that is Committed
// or being removed and that the node does not have leaves. What the node
// lacks is sent, a removal that failed is sent again as a removal, and an
// entry whose last sync failed for good — CONSTRAINT_ERROR or
// RESOURCE_EXHAUSTED — is dropped. The node goes Committed once every step
// went through.
//
// A list the node refuses does not keep the later steps from running; the
// node then stays Pending and the error names what failed. A fetch that
// fails ends the refresh, except of an endpoint's groups or bindings, which
// an endpoint without the cluster fails too. Without a Sync, with a refresh
// running, or for a node not held it is refused; a node with a sync under
// way or waiting answers BUSY (JointFabricDatastore.cpp:546-1711).
//
// A store that refuses a step's save ends the refresh with its error
// (ErrStore); a wipe of the datastore while the refresh runs ends it
// before its next step commits, as a removal of the node does. A node that
// would have more memberships, bindings or ACL entries than one node may,
// all endpoints together, ends it with ErrNoMemory before anything of the
// list is changed, as does one that lists more than maxEndpointsPerNode
// endpoints. What the datastore had of an endpoint the node no longer lists
// leaves with the endpoint.
func (d *Datastore) RefreshNode(ctx context.Context, nodeID datatype.NodeID) error {
	rf, rctx, err := d.beginRefresh(ctx, nodeID)
	if err != nil {
		return err
	}
	return d.runRefresh(rctx, rf)
}

// beginRefresh takes the node for a refresh and marks it Pending. The
// returned context carries the tables' generation the refresh commits
// against.
func (d *Datastore) beginRefresh(ctx context.Context, nodeID datatype.NodeID) (*refresh, context.Context, error) {
	now, timed := d.epochS()
	rf := &refresh{node: nodeID}
	var gen uint64
	err := d.updateThen(ctx, func() error {
		switch {
		case d.sync == nil:
			return ErrNoSync
		case d.refresh != nil:
			return ErrRefreshBusy
		case d.queues[nodeID] != nil:
			return spec.Errorf(contract.StatusBusy, "JointFabricDatastore: node 0x%016X has a sync under way", nodeID)
		}
		return d.setNodeLocked(nodeID, statePending, now, timed)
	}, func() {
		gen, rf.turn, d.refresh = d.gen, d.takeTurnLocked(nodeID, nil), rf
	})
	if err != nil {
		return nil, ctx, err
	}
	return rf, context.WithValue(ctx, genKey{}, gen), nil
}

// endRefresh gives the node back: what waited behind the refresh runs now.
func (d *Datastore) endRefresh(rf *refresh) {
	d.mu.Lock()
	if d.refresh == rf {
		d.refresh = nil
	}
	d.mu.Unlock()
	d.leave(rf.turn)
}

// runRefresh runs a refresh that began, then the syncs it left behind.
func (d *Datastore) runRefresh(ctx context.Context, rf *refresh) error {
	err := contained("refresh", func() error { return d.refreshNode(ctx, rf) })
	d.endRefresh(rf)
	return errors.Join(err, errors.Join(rf.failed...), d.runTurns(ctx, rf.retries))
}

func (d *Datastore) refreshNode(ctx context.Context, rf *refresh) error {
	endpoints, err := d.sync.FetchEndpointList(ctx, rf.node)
	if err != nil {
		return fmt.Errorf("%w: FetchEndpointList: %w", ErrSync, err)
	}
	if len(endpoints) > maxEndpointsPerNode {
		return fmt.Errorf("%w: node %d lists %d endpoints", ErrNoMemory, rf.node, len(endpoints))
	}
	var ids []datatype.EndpointNumber
	if err := d.commitMerge(ctx, rf.node, func() error {
		ids = d.refreshEndpointsLocked(rf.node, endpoints)
		return nil
	}); err != nil {
		return err
	}
	if err := d.refreshGroups(ctx, rf, ids); err != nil {
		return err
	}
	if err := d.refreshBindings(ctx, rf, ids); err != nil {
		return err
	}
	if err := d.refreshKeySets(ctx, rf); err != nil {
		return err
	}
	return d.refreshACLs(ctx, rf)
}

// commitMerge commits a merge that refuses before it changes anything;
// the merge's error, else the commit's. A node removed meanwhile gets no
// entry any more: ErrNotFound.
func (d *Datastore) commitMerge(ctx context.Context, node datatype.NodeID, merge func() error) error {
	var merr error
	if err := d.commit(ctx, func() {
		if d.nodeIndexLocked(node) < 0 {
			merr = ErrNotFound
			return
		}
		merr = merge()
	}); err != nil {
		return err
	}
	return merr
}

// step runs syncs of the refresh. One the node refuses is noted and the
// next runs; a refused save, a wipe and an ended context end the refresh.
func (rf *refresh) step(ctx context.Context, syncs []nodeSync) error {
	for _, s := range syncs {
		if err := s(ctx); err != nil {
			if ctx.Err() != nil || isCommitError(err) {
				return err
			}
			rf.fail(err)
		}
	}
	return nil
}

func (rf *refresh) fail(err error) {
	rf.failed = append(rf.failed, fmt.Errorf("%w: %w", ErrSync, err))
}

// isCommitError reports a sync's error that is its commit's — a refused
// save or a wipe — not the node's: a refresh ends on it.
func isCommitError(err error) bool {
	return errors.Is(err, ErrStore) || errors.Is(err, errWiped)
}

// bury records an entry the refresh drops as a tombstone when it was being
// removed; the oldest goes when there are bound of them (JointFabricDatastore.cpp:2815-2853).
func bury[E any, P synced[E]](tombstones *[]E, e P, bound int) {
	if !removing(e) {
		return
	}
	if len(*tombstones) >= bound {
		*tombstones = slices.Delete(*tombstones, 0, 1)
	}
	*tombstones = append(*tombstones, *e)
}

// dropRefused drops what the node refused with a failure no retry cures.
func dropRefused[E any, P synced[E]](list, tombstones *[]E, bound int, node datatype.NodeID) {
	drop(list, func(e *E) bool {
		if P(e).node() != node || !permanent(*P(e).status()) {
			return false
		}
		bury[E, P](tombstones, e, bound)
		return true
	})
}

// gone reports whether an entry the node does not have leaves the
// datastore: a Committed one was removed on the node, one being removed is
// removed. A Pending or CommitFailed add is still to be sent.
func gone[E any, P synced[E]](e P) bool {
	return e.status().State == stateCommitted || removing(e)
}

// refreshEndpointsLocked takes over the node's endpoints and returns the
// ones to fetch groups and bindings of, the root endpoint added when the
// node did not list it (JointFabricDatastore.cpp:610-664). The memberships
// and bindings of an endpoint the node no longer lists leave with it;
// connectedhomeip keeps them, and nothing visits them again.
func (d *Datastore) refreshEndpointsLocked(nodeID datatype.NodeID, endpoints []dsdef.DatastoreEndpointEntryStruct) []datatype.EndpointNumber {
	ids := make([]datatype.EndpointNumber, 0, len(endpoints)+1)
	for _, ep := range endpoints {
		ids = append(ids, ep.EndpointId)
		if d.hasEndpointLocked(nodeID, ep.EndpointId) != nil {
			d.t.Endpoints = append(d.t.Endpoints, dsdef.DatastoreEndpointEntryStruct{EndpointId: ep.EndpointId, NodeId: nodeID})
		}
	}
	d.t.Endpoints = slices.DeleteFunc(d.t.Endpoints, func(e dsdef.DatastoreEndpointEntryStruct) bool {
		return e.NodeId == nodeID && !slices.Contains(ids, e.EndpointId)
	})
	d.markLocked(dsdef.AttrNodeEndpointList)
	if !slices.Contains(ids, rootEndpoint) {
		ids = append(ids, rootEndpoint)
	}
	d.dropEndpointsLocked(func(node datatype.NodeID, ep datatype.EndpointNumber) bool {
		return node == nodeID && !slices.Contains(ids, ep)
	})
	return ids
}

// refreshGroups merges the endpoints' groups and syncs the memberships that
// are not Committed (JointFabricDatastore.cpp:667-857). An add whose key set the node still lacks
// waits for the key set step (refresh.groups): the node refuses such a group
// for good, and the next refresh would drop the membership. connectedhomeip
// sends it here, before the key set (:768-845, :1181-1370).
func (d *Datastore) refreshGroups(ctx context.Context, rf *refresh, endpoints []datatype.EndpointNumber) error {
	var fetched []fetchedList[dsdef.DatastoreGroupInformationEntryStruct]
	for _, ep := range endpoints {
		groups, err := d.sync.FetchEndpointGroupList(ctx, rf.node, ep)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("%w: FetchEndpointGroupList: %w", ErrSync, err)
			}
			continue // an endpoint without Groups fails too: its memberships stay
		}
		if fetched, err = appendFetched(fetched, rf.node, ep, groups, maxMembershipsPerNode); err != nil {
			return err
		}
	}
	if err := d.commitMerge(ctx, rf.node, func() error { return d.mergeGroupsLocked(rf.node, fetched) }); err != nil {
		return err
	}
	var syncs []nodeSync
	if err := d.commit(ctx, func() {
		dropRefused(&d.t.EndpointGroupIDs, &d.t.GroupTombstones, MaxGroups, rf.node)
		for i := range d.t.EndpointGroupIDs {
			e := &d.t.EndpointGroupIDs[i]
			if e.NodeId != rf.node || (e.StatusEntry.State == stateCommitted && !removing(e)) {
				continue
			}
			if removing(e) {
				requestRemoval(e)
			}
			if ks := d.owedKeySetLocked(e); ks != nil {
				rf.groups = append(rf.groups, d.groupSyncOf(rf.node, e.EndpointId, e.GroupId, ks, true))
				continue
			}
			syncs = append(syncs, d.groupSyncOf(rf.node, e.EndpointId, e.GroupId, nil, true))
		}
		d.markLocked(dsdef.AttrEndpointGroupIdList)
	}); err != nil {
		return err
	}
	return rf.step(ctx, syncs)
}

// owedKeySetLocked is the key set of an added membership's group while the
// node's entry of it is not Committed, nil for none.
func (d *Datastore) owedKeySetLocked(e *groupEntry) *uint16 {
	gi := d.groupIndexLocked(e.GroupId)
	if removing(e) || gi < 0 || d.t.Groups[gi].GroupKeySetId.Null {
		return nil
	}
	ks := d.t.Groups[gi].GroupKeySetId.Value
	if held := find(d.t.NodeKeySets, keySetAt(e.NodeId, ks)); held == nil || held.StatusEntry.State == stateCommitted {
		return nil
	}
	return &ks
}

// fetchedList is what the node has in a list of one of its endpoints.
type fetchedList[E any] struct {
	endpoint datatype.EndpointNumber
	entries  []E
}

// appendFetched adds an endpoint's list to those of the node; more entries
// than bound, the most one node has in all, are ErrNoMemory.
func appendFetched[E any](lists []fetchedList[E], node datatype.NodeID, ep datatype.EndpointNumber, entries []E, bound int) ([]fetchedList[E], error) {
	n := len(entries)
	for _, l := range lists {
		n += len(l.entries)
	}
	if n > bound {
		return nil, fmt.Errorf("%w: node 0x%016X lists more than %d entries", ErrNoMemory, node, bound)
	}
	return append(lists, fetchedList[E]{ep, entries}), nil
}

// staying counts the node's entries a merge keeps: not those that leave with
// it, nor those the refresh drops next.
func staying[E any, P synced[E]](list []E, node datatype.NodeID, leaves func(*E) bool) int {
	n := 0
	for i := range list {
		if e := P(&list[i]); e.node() == node && !leaves(&list[i]) && !permanent(*e.status()) {
			n++
		}
	}
	return n
}

// mergeGroupsLocked merges the groups fetched of the node's endpoints into its
// memberships (JointFabricDatastore.cpp:681-744). A merge that would leave the
// node with more than maxMembershipsPerNode is ErrNoMemory and changes
// nothing; connectedhomeip appends without a bound.
func (d *Datastore) mergeGroupsLocked(nodeID datatype.NodeID, fetched []fetchedList[dsdef.DatastoreGroupInformationEntryStruct]) error {
	type key struct {
		endpoint datatype.EndpointNumber
		group    datatype.GroupID
	}
	visited, there := map[datatype.EndpointNumber]bool{}, map[key]bool{}
	var added []groupEntry
	for _, l := range fetched {
		visited[l.endpoint] = true
		for _, g := range l.entries {
			k := key{l.endpoint, datatype.GroupID(g.GroupId)} //nolint:gosec // a group id
			if there[k] {
				continue
			}
			there[k] = true
			at := groupAt(nodeID, k.endpoint, k.group)
			if find(d.t.EndpointGroupIDs, at) != nil {
				continue
			}
			var e groupEntry
			e.NodeId, e.EndpointId, e.GroupId, e.StatusEntry.State = nodeID, k.endpoint, k.group, stateCommitted
			if find(d.t.GroupTombstones, at) != nil {
				requestRemoval(&e)
			}
			added = append(added, e)
		}
	}
	leaves := func(e *groupEntry) bool {
		return e.NodeId == nodeID && visited[e.EndpointId] && gone(e) && !there[key{e.EndpointId, e.GroupId}]
	}
	if n := staying(d.t.EndpointGroupIDs, nodeID, leaves) + len(added); n > maxMembershipsPerNode {
		return fmt.Errorf("%w: node 0x%016X would have %d memberships", ErrNoMemory, nodeID, n)
	}
	drop(&d.t.EndpointGroupIDs, leaves)
	d.t.EndpointGroupIDs = append(d.t.EndpointGroupIDs, added...)
	drop(&d.t.GroupTombstones, func(e *groupEntry) bool { return e.NodeId == nodeID && visited[e.EndpointId] })
	d.markLocked(dsdef.AttrEndpointGroupIdList)
	return nil
}

// refreshBindings merges the endpoints' bindings and writes the node's
// whole list: every binding but those being removed, which leave with the
// write. With nothing to have and nothing to remove there is no write — the
// node may not serve Binding at all (JointFabricDatastore.cpp:860-1069).
func (d *Datastore) refreshBindings(ctx context.Context, rf *refresh, endpoints []datatype.EndpointNumber) error {
	var fetched []fetchedList[dsdef.DatastoreEndpointBindingEntryStruct]
	for _, ep := range endpoints {
		bindings, err := d.sync.FetchEndpointBindingList(ctx, rf.node, ep)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("%w: FetchEndpointBindingList: %w", ErrSync, err)
			}
			continue
		}
		if fetched, err = appendFetched(fetched, rf.node, ep, bindings, maxBindingsPerNode); err != nil {
			return err
		}
	}
	if err := d.commitMerge(ctx, rf.node, func() error { return d.mergeBindingsLocked(rf.node, fetched) }); err != nil {
		return err
	}
	type key struct {
		endpoint datatype.EndpointNumber
		listID   uint16
	}
	var list []dsdef.DatastoreEndpointBindingEntryStruct
	written, removals := map[key]bool{}, false
	if err := d.commit(ctx, func() {
		dropRefused(&d.t.Bindings, &d.t.BindingTombstones, MaxGroups, rf.node)
		for i := range d.t.Bindings {
			e := &d.t.Bindings[i]
			switch {
			case e.NodeId != rf.node:
			case removing(e):
				removals = true
			default:
				list = append(list, e.Clone())
				written[key{e.EndpointId, e.ListId}] = true
			}
		}
		d.markLocked(dsdef.AttrEndpointBindingList)
	}); err != nil {
		return err
	}
	if len(list) == 0 && !removals {
		return nil
	}
	inWrite := func(e *bindingEntry) bool { return written[key{e.EndpointId, e.ListId}] }
	if err := d.sync.SyncBindings(ctx, rf.node, list); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: SyncBindings: %w", ErrSync, err)
		}
		rf.fail(fmt.Errorf("SyncBindings: %w", err))
		return d.writeRefused(ctx, rf, dsdef.AttrEndpointBindingList, func() []nodeSync {
			refused := markWriteFailed(d.t.Bindings, rf.node, inWrite, syncFailure(err))
			alone := make([]nodeSync, len(refused))
			for i := range refused {
				alone[i] = d.bindingSync(rf.node, refused[i].EndpointId, refused[i].ListId)
			}
			return alone
		})
	}
	return d.commit(ctx, func() {
		for i := range d.t.Bindings {
			if e := &d.t.Bindings[i]; e.NodeId == rf.node && inWrite(e) && !removing(e) {
				e.StatusEntry.State, e.StatusEntry.FailureCode = stateCommitted, 0
			}
		}
		// A removal requested while the list was written waits in the queue.
		drop(&d.t.Bindings, func(e *bindingEntry) bool { return e.NodeId == rf.node && removing(e) && !inWrite(e) })
		d.markLocked(dsdef.AttrEndpointBindingList)
	})
}

// mergeBindingsLocked merges the bindings fetched of the node's endpoints, by
// target, into its bindings; a new one gets a list id
// (JointFabricDatastore.cpp:872-944). A merge that would leave the node with
// more than maxBindingsPerNode, or finds no list id, is ErrNoMemory and
// changes nothing — the refresh then writes no truncated list to the node;
// connectedhomeip appends without a bound.
func (d *Datastore) mergeBindingsLocked(nodeID datatype.NodeID, fetched []fetchedList[dsdef.DatastoreEndpointBindingEntryStruct]) error {
	visited := map[datatype.EndpointNumber]bool{}
	var there []func(*bindingEntry) bool
	var added []bindingEntry
	for _, l := range fetched {
		visited[l.endpoint] = true
		for _, b := range l.entries {
			with := bindingWith(nodeID, b.EndpointId, b.Binding)
			there = append(there, with)
			if find(d.t.Bindings, with) != nil || find(added, with) != nil {
				continue
			}
			var e bindingEntry
			e.NodeId, e.EndpointId, e.Binding, e.StatusEntry.State = nodeID, b.EndpointId, b.Binding.Clone(), stateCommitted
			if find(d.t.BindingTombstones, with) != nil {
				requestRemoval(&e)
			}
			added = append(added, e)
		}
	}
	leaves := func(e *bindingEntry) bool {
		return e.NodeId == nodeID && visited[e.EndpointId] && gone(e) && !slices.ContainsFunc(there, func(with func(*bindingEntry) bool) bool { return with(e) })
	}
	if n := staying(d.t.Bindings, nodeID, leaves) + len(added); n > maxBindingsPerNode {
		return fmt.Errorf("%w: node 0x%016X would have %d bindings", ErrNoMemory, nodeID, n)
	}
	ids := d.listIDsLocked()
	for i := range added {
		id, err := ids.take()
		if err != nil {
			return err
		}
		added[i].ListId = id
	}
	drop(&d.t.Bindings, leaves)
	d.t.Bindings = append(d.t.Bindings, added...)
	drop(&d.t.BindingTombstones, func(e *bindingEntry) bool { return e.NodeId == nodeID && visited[e.EndpointId] })
	d.markLocked(dsdef.AttrEndpointBindingList)
	return nil
}

// markWriteFailed records on the node's entries that it refused its whole
// list, and returns the entries to send on their own. The node answers one
// status for the list, and the cause is an entry new to it: a status that
// would drop the entry is recorded when the write held one new entry; with
// several, each records FAILURE and is sent alone to get its own. A removal,
// which the write left out, never records a status that would drop it
// (JointFabricDatastore.cpp:487-544).
func markWriteFailed[E any, P synced[E]](entries []E, node datatype.NodeID, inWrite func(*E) bool, code contract.Status) (alone []E) {
	isNew := func(e *E) bool {
		return P(e).node() == node && inWrite(e) && P(e).status().State != stateCommitted
	}
	news := 0
	for i := range entries {
		if isNew(&entries[i]) {
			news++
		}
	}
	general := code
	if permanent(dsdef.DatastoreStatusEntryStruct{State: stateCommitFailed, FailureCode: code}) {
		general = contract.StatusFailure
	}
	for i := range entries {
		e := P(&entries[i])
		switch {
		case e.node() != node:
		case removing(e):
			requestRemoval(e)
			markFailed(e, general)
		case !isNew(&entries[i]):
		case news == 1 || general == code:
			markFailed(e, code)
		default:
			markFailed(e, general)
			alone = append(alone, entries[i])
		}
	}
	return alone
}

// writeRefused commits what mark makes of a refused whole-list write and
// queues the syncs it returns behind the refresh, as many as have room; the
// next refresh sends the rest.
func (d *Datastore) writeRefused(ctx context.Context, rf *refresh, attr datatype.AttributeID, mark func() []nodeSync) error {
	var alone []nodeSync
	return d.commitThen(ctx, func() {
		alone = mark()
		d.markLocked(attr)
	}, func() {
		for len(alone) > 0 && d.roomLocked(rf.node, len(alone)) != nil {
			alone = alone[:len(alone)-1]
		}
		if len(alone) > 0 {
			rf.retries = append(rf.retries, d.takeTurnLocked(rf.node, alone))
		}
	})
}

// refreshKeySets reconciles the node's key set entries with the key sets it
// lists: a removal of one it does not have is done, any other is sent; then
// the key sets it lacks are written (JointFabricDatastore.cpp:1071-1364), and the memberships that
// waited for them. Other nodes' entries are their own refreshes'.
func (d *Datastore) refreshKeySets(ctx context.Context, rf *refresh) error {
	ids, err := d.sync.FetchGroupKeySetList(ctx, rf.node)
	if err != nil {
		return fmt.Errorf("%w: FetchGroupKeySetList: %w", ErrSync, err)
	}
	for _, id := range ids {
		// The key set is fetched, as connectedhomeip fetches it, and taken
		// into nothing: the datastore is the source of the Joint Fabric's
		// epoch keys, so a held key set's keys and policy are never
		// replaced by what the node reports (a KeySetRead answers its keys
		// null), a key set the datastore does not hold is not adopted, and
		// the node's say-so enrols it as no recipient of a key set
		// (NodeKeySetList is written by the commands alone). connectedhomeip updates
		// the held entry with the node's and appends an unknown one
		// (JointFabricDatastore.cpp:1138-1155).
		if _, err := d.sync.FetchGroupKeySet(ctx, rf.node, id); err != nil {
			return fmt.Errorf("%w: FetchGroupKeySet %d: %w", ErrSync, id, err)
		}
	}
	var removals []nodeSync
	if err := d.commit(ctx, func() { removals = d.keySetRemovalsLocked(rf.node, ids) }); err != nil {
		return err
	}
	if err := rf.step(ctx, removals); err != nil {
		return err
	}
	var writes []nodeSync
	if err := d.commit(ctx, func() {
		held := func(e *nodeKeySetEntry) bool { return e.NodeId == rf.node && d.keySetIndexLocked(e.GroupKeySetId) >= 0 }
		drop(&d.t.NodeKeySets, func(e *nodeKeySetEntry) bool {
			if !held(e) || !permanent(e.StatusEntry) {
				return false
			}
			bury(&d.t.NodeKeySetTombstones, e, MaxGroupKeySet)
			return true
		})
		for i := range d.t.NodeKeySets {
			if e := &d.t.NodeKeySets[i]; held(e) && !removing(e) && e.StatusEntry.State != stateCommitted {
				writes = append(writes, d.keySetWrite(rf.node, e.GroupKeySetId))
			}
		}
		d.markLocked(dsdef.AttrNodeKeySetList)
	}); err != nil {
		return err
	}
	return rf.step(ctx, append(writes, rf.groups...))
}

// keySetRemovalsLocked brings back the tombstones of key sets the node
// still has and returns the removals to send (JointFabricDatastore.cpp:1080-1103, :1184-1217).
func (d *Datastore) keySetRemovalsLocked(node datatype.NodeID, ids []uint16) []nodeSync {
	drop(&d.t.NodeKeySetTombstones, func(t *nodeKeySetEntry) bool {
		if t.NodeId != node {
			return false
		}
		if slices.Contains(ids, t.GroupKeySetId) && find(d.t.NodeKeySets, keySetAt(node, t.GroupKeySetId)) == nil {
			e := *t
			e.StatusEntry.FailureCode = 0
			requestRemoval(&e)
			d.t.NodeKeySets = append(d.t.NodeKeySets, e)
		}
		return true
	})
	drop(&d.t.NodeKeySets, func(e *nodeKeySetEntry) bool {
		switch {
		case e.NodeId != node || !removing(e):
			return false
		case !slices.Contains(ids, e.GroupKeySetId):
			return true // the node would answer the removal NOT_FOUND
		case permanent(e.StatusEntry):
			bury(&d.t.NodeKeySetTombstones, e, MaxGroupKeySet)
			return true
		}
		return false
	})
	var syncs []nodeSync
	for i := range d.t.NodeKeySets {
		if e := &d.t.NodeKeySets[i]; e.NodeId == node && removing(e) {
			requestRemoval(e)
			syncs = append(syncs, d.keySetSync(node, e.GroupKeySetId))
		}
	}
	d.markLocked(dsdef.AttrNodeKeySetList)
	return syncs
}

// keySetWrite writes the stored key set to the node for the node's entry of
// it, as it is when the write starts. An entry that is being removed by
// then is left to the removal in the queue.
func (d *Datastore) keySetWrite(node datatype.NodeID, id uint16) nodeSync {
	return syncOf(d, entrySync[nodeKeySetEntry, *nodeKeySetEntry]{
		list: &d.t.NodeKeySets, attr: dsdef.AttrNodeKeySetList, at: keySetAt(node, id), strict: true,
		send: func(e nodeKeySetEntry) func(context.Context) error {
			i := d.keySetIndexLocked(id)
			if i < 0 || removing(&e) {
				return nil
			}
			ks := d.t.GroupKeySets[i].Clone()
			return func(ctx context.Context) error { return d.sync.SyncGroupKeySet(ctx, node, ks) }
		},
	})
}

// refreshACLs merges the node's ACL and writes the whole list back, without
// the entries being removed; the node is Committed when that and every step
// before went through (JointFabricDatastore.cpp:1366-1709).
func (d *Datastore) refreshACLs(ctx context.Context, rf *refresh) error {
	acls, err := d.sync.FetchACLList(ctx, rf.node)
	if err != nil {
		return fmt.Errorf("%w: FetchACLList: %w", ErrSync, err)
	}
	if err := d.commitMerge(ctx, rf.node, func() error { return d.mergeACLsLocked(rf.node, acls) }); err != nil {
		return err
	}
	var list []dsdef.DatastoreACLEntryStruct
	written := map[uint16]aclValue{}
	if err := d.commit(ctx, func() {
		dropRefused(&d.t.ACLs, &d.t.ACLTombstones, MaxACLs, rf.node)
		for i := range d.t.ACLs {
			if e := &d.t.ACLs[i]; e.NodeID == rf.node && !removing(e) {
				list = append(list, e.encode())
				written[e.ListID] = e.clone()
			}
		}
		d.markLocked(dsdef.AttrNodeAclList)
	}); err != nil {
		return err
	}
	inWrite := func(e *aclEntry) bool { _, ok := written[e.ListID]; return ok }
	if err := d.sync.SyncACLs(ctx, rf.node, list); err != nil {
		failure := fmt.Errorf("%w: SyncACLs: %w", ErrSync, err)
		if ctx.Err() != nil {
			return failure
		}
		return errors.Join(failure, d.writeRefused(ctx, rf, dsdef.AttrNodeAclList, func() []nodeSync {
			refused := markWriteFailed(d.t.ACLs, rf.node, inWrite, syncFailure(err))
			alone := make([]nodeSync, len(refused))
			for i := range refused {
				alone[i] = d.aclSync(rf.node, refused[i].ListID)
			}
			return alone
		}))
	}
	now, timed := d.epochS()
	return d.commitMerge(ctx, rf.node, func() error {
		for i := range d.t.ACLs {
			e := &d.t.ACLs[i]
			v, ok := written[e.ListID]
			if e.NodeID != rf.node || !ok {
				continue
			}
			// An entry updated meanwhile keeps its state: its own sync is in
			// the queue and replaces the value written here.
			e.nodeHolds(v)
			if e.Superseded == nil && !removing(e) {
				e.StatusEntry.State, e.StatusEntry.FailureCode = stateCommitted, 0
			}
		}
		drop(&d.t.ACLs, func(e *aclEntry) bool { return e.NodeID == rf.node && removing(e) && !inWrite(e) })
		d.markLocked(dsdef.AttrNodeAclList)
		if len(rf.failed) > 0 {
			return nil // the node stays Pending
		}
		return d.setNodeLocked(rf.node, stateCommitted, now, timed)
	})
}

// mergeACLsLocked merges the node's fetched ACL, matched by value: the
// node's entries carry no list id (JointFabricDatastore.cpp:1372-1564). A fetched value is
//
//   - an entry's own: the node has the entry;
//   - a tombstone's: it comes back as an entry being removed;
//   - one an entry supersedes: the update has not reached the node. An
//     update the node refused for good is taken back, or the write would
//     take the old value from the node as well;
//   - any other: added on the node, taken over as Committed.
//
// The write replaces the node's list, so an entry that does not fit
// the node's MaxACLs would be lost with it: the refresh ends with
// RESOURCE_EXHAUSTED before the write. A tombstoned value that does not fit
// is meant to go, and the write takes it. A fetched list longer than
// MaxACLs is ErrNoMemory before anything changes.
func (d *Datastore) mergeACLsLocked(node datatype.NodeID, acls []dsdef.DatastoreACLEntryStruct) error {
	if len(acls) > MaxACLs {
		return fmt.Errorf("%w: node %d lists %d ACL entries", ErrNoMemory, node, len(acls))
	}
	fetched := make([]aclValue, len(acls))
	for i, a := range acls {
		fetched[i] = aclValueOf(a.AclEntry)
	}
	// What the refresh drops next leaves room already.
	room := MaxACLs - entriesOf(d.t.ACLs, node)
	for i := range d.t.ACLs {
		if e := &d.t.ACLs[i]; e.NodeID == node && permanent(e.StatusEntry) && !e.restorable(fetched) {
			room++
		}
	}
	ids := d.listIDsLocked()
	seen := map[uint16]bool{}
	take := func(v aclValue) *aclEntry {
		if room <= 0 {
			return nil
		}
		id, err := ids.take()
		if err != nil {
			return nil
		}
		room--
		e := aclEntry{NodeID: node, ListID: id, aclValue: v, StatusEntry: dsdef.DatastoreStatusEntryStruct{State: stateCommitted}}
		seen[e.ListID] = true
		d.t.ACLs = append(d.t.ACLs, e)
		return &d.t.ACLs[len(d.t.ACLs)-1]
	}
	var leftOut []aclValue
	homeless := 0
	for _, v := range fetched {
		if d.seeACLLocked(node, v, seen) {
			continue
		}
		buried := func(t *aclEntry) bool { return t.NodeID == node && t.stands(v) }
		if find(d.t.ACLTombstones, buried) != nil {
			if e := take(v); e != nil {
				requestRemoval(e)
				drop(&d.t.ACLTombstones, buried)
			} else {
				leftOut = append(leftOut, v)
			}
			continue
		}
		if !d.seeSupersededLocked(node, v, seen) && take(v) == nil {
			homeless++
		}
	}
	drop(&d.t.ACLs, func(e *aclEntry) bool { return e.NodeID == node && !seen[e.ListID] && gone(e) })
	d.markLocked(dsdef.AttrNodeAclList)
	if homeless > 0 {
		return spec.Errorf(contract.StatusResourceExhausted, "JointFabricDatastore: NodeACLList has no room for %d entries of node 0x%016X", homeless, node)
	}
	drop(&d.t.ACLTombstones, func(t *aclEntry) bool {
		return t.NodeID == node && !slices.ContainsFunc(leftOut, t.stands)
	})
	return nil
}

// seeACLLocked marks the node's entries of the value v as seen.
func (d *Datastore) seeACLLocked(node datatype.NodeID, v aclValue, seen map[uint16]bool) bool {
	found := false
	for i := range d.t.ACLs {
		if e := &d.t.ACLs[i]; e.NodeID == node && e.equal(v) {
			seen[e.ListID], found = true, true
		}
	}
	return found
}

// seeSupersededLocked marks the node's entries that supersede v as seen and
// takes back an update the node refused for good.
func (d *Datastore) seeSupersededLocked(node datatype.NodeID, v aclValue, seen map[uint16]bool) bool {
	found := false
	for i := range d.t.ACLs {
		e := &d.t.ACLs[i]
		if e.NodeID != node || e.Superseded == nil || !e.Superseded.equal(v) {
			continue
		}
		seen[e.ListID], found = true, true
		if permanent(e.StatusEntry) && !removing(e) {
			e.aclValue, e.Superseded = *e.Superseded, nil
			e.StatusEntry.State, e.StatusEntry.FailureCode = stateCommitted, 0
		}
	}
	return found
}

// restorable reports an entry whose refused update is taken back because
// the node still has the value before it.
func (e *aclEntry) restorable(fetched []aclValue) bool {
	return !removing(e) && e.Superseded != nil && slices.ContainsFunc(fetched, e.Superseded.equal)
}
