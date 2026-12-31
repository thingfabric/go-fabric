// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
)

// cover is what the entries of one ACL grant one source Operate on. It is built
// in one pass over the entries and asked once per binding and per grant: a
// device decides how long both lists are.
type cover struct {
	// whole is a grant that names neither an endpoint nor a cluster.
	whole bool
	// own are the endpoints of the endpoint-wide targets in entries of the
	// operation's shape for the source, which a drop may take; endpoints are
	// those of all others.
	own, endpoints map[datatype.EndpointNumber]struct{}
	// clusters are granted on every endpoint, pairs on one.
	clusters map[datatype.ClusterID]struct{}
	pairs    map[pair]struct{}
}

// coverOf is the device's rule (aclrule.CASEGrant) for all pairs at once. A
// target with a device type covers nothing: a [State] carries no endpoint's
// device types.
func coverOf(entries []acldef.AccessControlEntryStruct, source datatype.NodeID) *cover {
	c := &cover{
		own: map[datatype.EndpointNumber]struct{}{}, endpoints: map[datatype.EndpointNumber]struct{}{},
		clusters: map[datatype.ClusterID]struct{}{}, pairs: map[pair]struct{}{},
	}
	for _, e := range entries {
		if e.AuthMode != acldef.AccessControlEntryAuthModeCase || !aclrule.GrantedBy(datatype.Privilege(e.Privilege)).Grants(datatype.PrivilegeOperate) {
			continue
		}
		// A null or empty subjects or targets list is the wildcard either way.
		if !e.Subjects.Null && !aclrule.SubjectMatches(e.Subjects.Value, source, nil) {
			continue
		}
		if e.Targets.Null || len(e.Targets.Value) == 0 {
			c.whole = true
			continue
		}
		wide := c.endpoints
		if editable(e, source) {
			wide = c.own
		}
		for _, t := range e.Targets.Value {
			switch {
			case !t.DeviceType.Null:
			case t.Cluster.Null && t.Endpoint.Null:
				c.whole = true
			case t.Cluster.Null:
				wide[t.Endpoint.Value] = struct{}{}
			case t.Endpoint.Null:
				c.clusters[t.Cluster.Value] = struct{}{}
			default:
				c.pairs[pair{endpoint: t.Endpoint.Value, cluster: t.Cluster.Value}] = struct{}{}
			}
		}
	}
	return c
}

// covers reports whether the source may Operate on p. A whole endpoint is
// covered by a grant of all its clusters only.
func (c *cover) covers(p pair) bool { return has(c.own, p.endpoint) || c.coversBesideOwn(p) }

// coversBesideOwn is covers without the endpoint-wide target the operation wrote
// for the source.
func (c *cover) coversBesideOwn(p pair) bool {
	return c.whole || has(c.endpoints, p.endpoint) || !p.all && (has(c.clusters, p.cluster) || has(c.pairs, p))
}

func has[K comparable](set map[K]struct{}, k K) bool { _, ok := set[k]; return ok }

// covered reports whether an entry of entries grants source Operate on p.
func covered(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, p pair) bool {
	return coverOf(entries, source).covers(p)
}

// needs are the pairs one source's bindings need on one node.
type needs struct {
	pairs map[pair]struct{}
	// clusters are those bound one by one, by endpoint.
	clusters map[datatype.EndpointNumber][]datatype.ClusterID
}

func newNeeds() *needs {
	return &needs{pairs: map[pair]struct{}{}, clusters: map[datatype.EndpointNumber][]datatype.ClusterID{}}
}

// add reports whether p is new.
func (n *needs) add(p pair) bool {
	if has(n.pairs, p) {
		return false
	}
	n.pairs[p] = struct{}{}
	if !p.all {
		n.clusters[p.endpoint] = append(n.clusters[p.endpoint], p.cluster)
	}
	return true
}

// restOn reports whether one of the needs works through the grant of p to their
// source, a target in an entry of the operation's shape of the ACL c is of:
//
//   - a binding names p itself;
//   - p is a cluster of an endpoint bound without one, and no endpoint-wide
//     grant covers that binding: it reaches the clusters granted one by one;
//   - p is a whole endpoint, and a binding of one of its clusters is covered by
//     nothing else.
//
// A need that is uncovered with the grant is none of them and blocks nothing: no
// drop can take from it a grant it does not have.
func (n *needs) restOn(p pair, c *cover) bool {
	if has(n.pairs, p) {
		return true
	}
	if !p.all {
		wide := pair{endpoint: p.endpoint, all: true}
		return has(n.pairs, wide) && !c.covers(wide)
	}
	for _, cluster := range n.clusters[p.endpoint] {
		if !c.coversBesideOwn(pair{endpoint: p.endpoint, cluster: cluster}) {
			return true
		}
	}
	return false
}
