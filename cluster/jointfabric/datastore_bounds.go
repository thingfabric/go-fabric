// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"slices"

	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/datatype"
)

// dropNodeLocked removes every entry of the node but the NodeList one.
func (d *Datastore) dropNodeLocked(node datatype.NodeID) {
	d.dropEndpointsLocked(func(n datatype.NodeID, _ datatype.EndpointNumber) bool { return n == node })
	d.t.Endpoints = slices.DeleteFunc(d.t.Endpoints, func(e dsdef.DatastoreEndpointEntryStruct) bool { return e.NodeId == node })
	if drop(&d.t.NodeKeySets, ofNode[nodeKeySetEntry](node)) {
		d.markLocked(dsdef.AttrNodeKeySetList)
	}
	drop(&d.t.NodeKeySetTombstones, ofNode[nodeKeySetEntry](node))
	if drop(&d.t.ACLs, ofNode[aclEntry](node)) {
		d.markLocked(dsdef.AttrNodeAclList)
	}
	drop(&d.t.ACLTombstones, ofNode[aclEntry](node))
	d.markLocked(dsdef.AttrNodeEndpointList)
}

func ofNode[E any, P synced[E]](node datatype.NodeID) func(*E) bool {
	return func(e *E) bool { return P(e).node() == node }
}

// dropEndpointsLocked removes the memberships and bindings of the endpoints
// pred matches.
func (d *Datastore) dropEndpointsLocked(pred func(datatype.NodeID, datatype.EndpointNumber) bool) {
	group := func(e *groupEntry) bool { return pred(e.NodeId, e.EndpointId) }
	binding := func(e *bindingEntry) bool { return pred(e.NodeId, e.EndpointId) }
	if drop(&d.t.EndpointGroupIDs, group) {
		d.markLocked(dsdef.AttrEndpointGroupIdList)
	}
	drop(&d.t.GroupTombstones, group)
	if drop(&d.t.Bindings, binding) {
		d.markLocked(dsdef.AttrEndpointBindingList)
	}
	drop(&d.t.BindingTombstones, binding)
}

// shrink holds loaded tables to the bounds the changes keep: a record of an
// earlier build may have entries of nodes that were removed, of endpoints a
// node no longer lists, and more of one node than it may have. A refresh
// takes over again what is still on a node. A node known by a key set entry
// alone was put there by [Datastore.ForceAddNodeKeySetEntry] and stays.
func (d *Datastore) shrink() {
	listed := map[datatype.NodeID]bool{}
	for i := range d.t.Nodes {
		listed[d.t.Nodes[i].NodeId] = true
	}
	removed := map[datatype.NodeID]bool{}
	type endpoint struct {
		node datatype.NodeID
		id   datatype.EndpointNumber
	}
	endpoints := map[endpoint]bool{}
	for i := range d.t.Endpoints {
		e := &d.t.Endpoints[i]
		endpoints[endpoint{e.NodeId, e.EndpointId}] = true
		removed[e.NodeId] = !listed[e.NodeId]
	}
	for i := range d.t.ACLs {
		removed[d.t.ACLs[i].NodeID] = !listed[d.t.ACLs[i].NodeID]
	}
	for node, gone := range removed {
		if gone {
			d.dropNodeLocked(node)
		}
	}
	d.dropEndpointsLocked(func(node datatype.NodeID, ep datatype.EndpointNumber) bool {
		return !listed[node] || (ep != rootEndpoint && !endpoints[endpoint{node, ep}])
	})
	clip(&d.t.EndpointGroupIDs, maxMembershipsPerNode)
	clip(&d.t.Bindings, maxBindingsPerNode)
	clip(&d.t.ACLs, MaxACLs)
	clear(d.dirty)
}

// clip keeps the first bound entries of each node.
func clip[E any, P synced[E]](list *[]E, bound int) {
	kept := map[datatype.NodeID]int{}
	drop(list, func(e *E) bool {
		kept[P(e).node()]++
		return kept[P(e).node()] > bound
	})
}
