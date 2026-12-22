// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"fmt"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
)

// pair is one (endpoint, cluster) a link needs on its target node; all is
// the whole endpoint, a binding without a cluster.
type pair struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	all      bool
}

func pairOf(l Link) pair {
	if l.Cluster == nil {
		return pair{endpoint: l.Target.Endpoint, all: true}
	}
	return pair{endpoint: l.Target.Endpoint, cluster: *l.Cluster}
}

func (p pair) grant(subject, node datatype.NodeID) Grant {
	g := Grant{Subject: subject, Target: Endpoint{Node: node, Endpoint: p.endpoint}}
	if !p.all {
		c := p.cluster
		g.Cluster = &c
	}
	return g
}

func (p pair) target() acldef.AccessControlTargetStruct {
	t := acldef.AccessControlTargetStruct{
		Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(p.endpoint), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
	}
	if !p.all {
		t.Cluster = spec.ValueOf(p.cluster)
	}
	return t
}

// is reports whether t is exactly the target p writes.
func (p pair) is(t acldef.AccessControlTargetStruct) bool {
	if t.Endpoint.Null || t.Endpoint.Value != p.endpoint || !t.DeviceType.Null {
		return false
	}
	if p.all {
		return t.Cluster.Null
	}
	return !t.Cluster.Null && t.Cluster.Value == p.cluster
}

// intent is what one target node's ACL write recomputes on the fresh
// read: the pairs to ensure (creation) or to drop while keep stays
// covered (removal), with the node's limits.
type intent struct {
	ensure []pair
	drop   []pair
	keep   []pair
	limits Limits
}

// PlanLinks plans the links req asks for on s: the source endpoint's new
// Binding list with a binding per link it lacks, and on every target node
// the grants not yet covered — added to the source's entry of the
// operation's shape while it has room for targets, else in a new entry of
// that shape. A link that stands, a binding present and a grant covered,
// changes nothing, so planning a request twice yields an [Plan.Empty]
// plan the second time.
//
// A target on the source node is a same-node link: its binding is
// planned and no grant, and s needs no ACL for the node. The source
// dispatches such a binding locally, with no session and so no subject a
// grant could name — as matter.js's BindingManager resolves it
// (packages/node/src/behaviors/binding/BindingManager.ts:258, :306-311)
// and go-fabric's device mirrors (binding/resolve.go).
//
// Refused before any write: a target without clusters ([ErrNoClusters], [ErrConflictingClusters]),
// a target node s carries no ACL for ([ErrUnknownNode]), a source endpoint
// without a Binding list (client.ErrNoList), and on a node whose ACL must
// change, unknown limits ([ErrLimitsUnknown]) or more entries than
// AccessControlEntriesPerFabric ([ErrACLEntriesExhausted]), each in a
// [*Refusal].
func PlanLinks(s State, req Request) (Plan, error) {
	source := req.Source
	list, ok := s.Bindings[source.Endpoint]
	if !ok {
		return Plan{}, fmt.Errorf("%w: no Binding list on node 0x%016X endpoint %d", client.ErrNoList, uint64(source.Node), source.Endpoint)
	}
	var links []Link
	for _, t := range req.Targets {
		if _, ok := s.ACL[t.Node]; !ok && t.Node != source.Node {
			return Plan{}, &Refusal{Node: t.Node, Err: ErrUnknownNode}
		}
		switch {
		case t.AllClusters && len(t.Clusters) > 0:
			return Plan{}, &Refusal{Node: t.Node, Err: ErrConflictingClusters}
		case t.AllClusters:
			links = appendLink(links, Link{Source: source, Target: t.Endpoint})
		case len(t.Clusters) == 0:
			return Plan{}, &Refusal{Node: t.Node, Err: ErrNoClusters}
		default:
			for _, c := range t.Clusters {
				links = appendLink(links, Link{Source: source, Target: t.Endpoint, Cluster: &c})
			}
		}
	}
	p := Plan{Source: source, links: links, intents: map[datatype.NodeID]intent{}}
	p.Bindings, p.AddedBindings = ensureBindings(list, links)
	for _, node := range targetNodes(links) {
		in := intent{limits: s.ACL[node].Limits}
		for _, l := range links {
			if l.Target.Node == node {
				in.ensure = append(in.ensure, pairOf(l))
			}
		}
		p.intents[node] = in
		np, err := planNode(s.ACL[node].Entries, source.Node, node, in)
		if err != nil {
			return Plan{}, err
		}
		if len(np.Added) > 0 {
			p.ACL = append(p.ACL, np)
		}
	}
	return p, nil
}

// PlanRemoval plans removing l on s: the binding off the source
// endpoint's list, then on the target node every target of the
// operation's shape for l's pair that no remaining binding of the source
// node needs — dropped only while every pair still bound toward the node
// stays covered without it, and an entry left without targets deleted
// rather than written empty (an entry without targets grants the whole
// node). The grant is dropped whether or not the binding is on the list:
// removing a link whose binding is absent still drops a grant of the
// operation's shape for its pair that no remaining binding needs — the
// [Orphan] [Evaluate] reports — and a removal of a link of which neither
// stands changes nothing. A same-node link removes the binding only, and
// s needs no ACL for the node.
func PlanRemoval(s State, l Link) (Plan, error) {
	list, ok := s.Bindings[l.Source.Endpoint]
	if !ok {
		return Plan{}, fmt.Errorf("%w: no Binding list on node 0x%016X endpoint %d", client.ErrNoList, uint64(l.Source.Node), l.Source.Endpoint)
	}
	if l.Target.Node == l.Source.Node {
		p := Plan{Source: l.Source, removal: true, link: l, intents: map[datatype.NodeID]intent{}}
		p.Bindings, p.RemovedBindings = removeBinding(list, l)
		return p, nil
	}
	acl, ok := s.ACL[l.Target.Node]
	if !ok {
		return Plan{}, &Refusal{Node: l.Target.Node, Err: ErrUnknownNode}
	}
	p := Plan{Source: l.Source, removal: true, link: l, intents: map[datatype.NodeID]intent{}}
	p.Bindings, p.RemovedBindings = removeBinding(list, l)
	after := maps.Clone(s.Bindings)
	after[l.Source.Endpoint] = p.Bindings
	keep := neededPairs(after, l.Source.Node, l.Target.Node)
	in := intent{keep: keep, limits: acl.Limits}
	if want := pairOf(l); !slices.Contains(keep, want) {
		in.drop = []pair{want}
	}
	p.intents[l.Target.Node] = in
	np, err := planNode(acl.Entries, l.Source.Node, l.Target.Node, in)
	if err != nil {
		return Plan{}, err
	}
	if len(np.Removed) > 0 {
		p.ACL = append(p.ACL, np)
	}
	return p, nil
}

func appendLink(links []Link, l Link) []Link {
	for _, have := range links {
		if have.Target == l.Target && pairOf(have) == pairOf(l) {
			return links
		}
	}
	return append(links, l)
}

// targetNodes are the links' target nodes but the source's own, ascending:
// a same-node link needs no grant.
func targetNodes(links []Link) []datatype.NodeID {
	var nodes []datatype.NodeID
	for _, l := range links {
		if l.Target.Node != l.Source.Node && !slices.Contains(nodes, l.Target.Node) {
			nodes = append(nodes, l.Target.Node)
		}
	}
	slices.Sort(nodes)
	return nodes
}

// neededPairs are the pairs the source node's unicast bindings toward
// node need, over every endpoint's list.
func neededPairs(bindings map[datatype.EndpointNumber][]bindingdef.TargetStruct, source, node datatype.NodeID) []pair {
	var out []pair
	for _, ep := range slices.Sorted(maps.Keys(bindings)) {
		for _, b := range bindings[ep] {
			l, ok := linkOf(Endpoint{Node: source, Endpoint: ep}, b)
			if !ok || l.Target.Node != node {
				continue
			}
			if p := pairOf(l); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// linkOf is the link of a unicast binding, false for a group binding or
// one without a node and an endpoint.
func linkOf(source Endpoint, b bindingdef.TargetStruct) (Link, bool) {
	if b.Group != nil || b.Node == nil || b.Endpoint == nil {
		return Link{}, false
	}
	l := Link{Source: source, Target: Endpoint{Node: *b.Node, Endpoint: *b.Endpoint}}
	if b.Cluster != nil {
		c := *b.Cluster
		l.Cluster = &c
	}
	return l, true
}

func bindingOf(l Link) bindingdef.TargetStruct {
	node, ep := l.Target.Node, l.Target.Endpoint
	b := bindingdef.TargetStruct{Node: &node, Endpoint: &ep}
	if l.Cluster != nil {
		c := *l.Cluster
		b.Cluster = &c
	}
	return b
}

// sameBinding compares two bindings field by field, FabricIndex apart.
func sameBinding(a, b bindingdef.TargetStruct) bool {
	return eqPtr(a.Node, b.Node) && eqPtr(a.Group, b.Group) && eqPtr(a.Endpoint, b.Endpoint) && eqPtr(a.Cluster, b.Cluster)
}

func eqPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// ensureBindings is list with a binding appended for every link it lacks.
func ensureBindings(list []bindingdef.TargetStruct, links []Link) (out, added []bindingdef.TargetStruct) {
	out = slices.Clone(list)
	for _, l := range links {
		b := bindingOf(l)
		if slices.ContainsFunc(out, func(have bindingdef.TargetStruct) bool { return sameBinding(have, b) }) {
			continue
		}
		out = append(out, b)
		added = append(added, b)
	}
	return out, added
}

// removeBinding is list without l's binding.
func removeBinding(list []bindingdef.TargetStruct, l Link) (out, removed []bindingdef.TargetStruct) {
	b := bindingOf(l)
	for _, have := range list {
		if sameBinding(have, b) {
			removed = append(removed, have)
			continue
		}
		out = append(out, have)
	}
	return out, removed
}

// editable reports an entry of the operation's shape for source: Operate,
// CASE, source the one subject, no AuxiliaryType, and at least one target,
// each with an endpoint and without a device type.
func editable(e acldef.AccessControlEntryStruct, source datatype.NodeID) bool {
	if e.Privilege != acldef.AccessControlEntryPrivilegeOperate || e.AuthMode != acldef.AccessControlEntryAuthModeCase || e.AuxiliaryType != nil {
		return false
	}
	if e.Subjects.Null || len(e.Subjects.Value) != 1 || e.Subjects.Value[0] != uint64(source) {
		return false
	}
	if e.Targets.Null || len(e.Targets.Value) == 0 {
		return false
	}
	for _, t := range e.Targets.Value {
		if t.Endpoint.Null || !t.DeviceType.Null {
			return false
		}
	}
	return true
}

// contractEntry is e as the covering rule reads it: a null or empty
// subjects or targets list is the wildcard either way.
func contractEntry(e acldef.AccessControlEntryStruct) contract.ACLEntry {
	out := contract.ACLEntry{
		FabricIndex: e.FabricIndex,
		Privilege:   datatype.Privilege(e.Privilege),
		AuthMode:    datatype.AuthMode(e.AuthMode),
	}
	if !e.Subjects.Null {
		out.Subjects = e.Subjects.Value
	}
	if !e.Targets.Null {
		for _, t := range e.Targets.Value {
			var ct contract.ACLTarget
			if !t.Cluster.Null {
				c := t.Cluster.Value
				ct.Cluster = &c
			}
			if !t.Endpoint.Null {
				ep := t.Endpoint.Value
				ct.Endpoint = &ep
			}
			if !t.DeviceType.Null {
				dt := t.DeviceType.Value
				ct.DeviceType = &dt
			}
			out.Targets = append(out.Targets, ct)
		}
	}
	return out
}

// noDeviceTypes is the device-type lookup of a [State], which carries no
// endpoint's device types: a device-type target never covers.
func noDeviceTypes(datatype.DeviceTypeID) bool { return false }

// covered reports whether an entry of entries grants source Operate on p:
// for a cluster, the device's rule (aclrule.CASEGrant); for the whole
// endpoint, an entry whose subjects and privilege pass the same rule and
// whose targets cover every cluster of the endpoint — none, or one without
// a cluster and a device type naming the endpoint or none.
func covered(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, p pair) bool {
	for _, e := range entries {
		ce := contractEntry(e)
		if !p.all {
			if aclrule.CASEGrant(ce, source, nil, p.endpoint, p.cluster, noDeviceTypes).Grants(datatype.PrivilegeOperate) {
				return true
			}
			continue
		}
		if ce.AuthMode != datatype.AuthModeCASE || !aclrule.SubjectMatches(ce.Subjects, source, nil) || !aclrule.GrantedBy(ce.Privilege).Grants(datatype.PrivilegeOperate) {
			continue
		}
		if len(ce.Targets) == 0 {
			return true
		}
		for _, t := range ce.Targets {
			if t.Cluster == nil && t.DeviceType == nil && (t.Endpoint == nil || *t.Endpoint == p.endpoint) {
				return true
			}
		}
	}
	return false
}

// planNode applies in to one node's entries: the new list and its diff,
// or the refusal.
func planNode(entries []acldef.AccessControlEntryStruct, source, node datatype.NodeID, in intent) (NodePlan, error) {
	np := NodePlan{Node: node}
	if len(in.ensure) > 0 {
		out, added, err := ensureGrants(entries, source, node, in.ensure, in.limits)
		if err != nil {
			return NodePlan{}, err
		}
		np.Entries = out
		for _, p := range added {
			np.Added = append(np.Added, p.grant(source, node))
		}
		return np, nil
	}
	out, removed := dropGrants(entries, source, in.drop, in.keep)
	np.Entries = out
	for _, p := range removed {
		np.Removed = append(np.Removed, p.grant(source, node))
	}
	return np, nil
}

// ensureGrants adds a target for every pair of want that entries do not
// cover: into the first entry of the operation's shape for source with
// room for targets, else into a new one.
func ensureGrants(entries []acldef.AccessControlEntryStruct, source, node datatype.NodeID, want []pair, limits Limits) (out []acldef.AccessControlEntryStruct, added []pair, err error) {
	for _, p := range want {
		if !covered(entries, source, p) && !slices.Contains(added, p) {
			added = append(added, p)
		}
	}
	if len(added) == 0 {
		return entries, nil, nil
	}
	if !limits.known() {
		return nil, nil, &Refusal{Node: node, Err: ErrLimitsUnknown}
	}
	out = slices.Clone(entries)
	room := int(limits.TargetsPerEntry)
	for _, p := range added {
		placed := false
		for i := range out {
			if editable(out[i], source) && len(out[i].Targets.Value) < room {
				out[i].Targets = spec.ValueOf(append(slices.Clone(out[i].Targets.Value), p.target()))
				placed = true
				break
			}
		}
		if !placed {
			out = append(out, acldef.AccessControlEntryStruct{
				Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
				Subjects: spec.ValueOf([]uint64{uint64(source)}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{p.target()}),
			})
		}
	}
	if len(out) > int(limits.EntriesPerFabric) {
		return nil, nil, &Refusal{Node: node, Needed: len(out), Limit: int(limits.EntriesPerFabric), Err: ErrACLEntriesExhausted}
	}
	return out, added, nil
}

// dropGrants removes, from the entries of the operation's shape for
// source, the targets exactly of each pair of drop, as long as no pair of
// keep covered before the drop is left uncovered by it; an entry left
// without targets is deleted.
func dropGrants(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, drop, keep []pair) (out []acldef.AccessControlEntryStruct, removed []pair) {
	out = entries
	for _, p := range drop {
		candidate, changed := withoutTarget(out, source, p)
		if !changed {
			continue
		}
		if keepsCovered(out, candidate, source, keep) {
			out = candidate
			removed = append(removed, p)
		}
	}
	return out, removed
}

// keepsCovered reports whether every pair of keep covered on before is
// still covered on after, the check a drop of a grant must pass. A pair
// already uncovered on before blocks nothing: no drop can take from it a
// grant it does not have, and refusing for it would keep every grant the
// drop was meant to withdraw.
func keepsCovered(before, after []acldef.AccessControlEntryStruct, source datatype.NodeID, keep []pair) bool {
	return !slices.ContainsFunc(keep, func(k pair) bool { return covered(before, source, k) && !covered(after, source, k) })
}

// withoutTarget is entries with p's target taken out of every entry of
// the operation's shape for source, an entry left without targets
// deleted; false when no entry held it.
func withoutTarget(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, p pair) ([]acldef.AccessControlEntryStruct, bool) {
	out := make([]acldef.AccessControlEntryStruct, 0, len(entries))
	changed := false
	for _, e := range entries {
		if !editable(e, source) || !slices.ContainsFunc(e.Targets.Value, p.is) {
			out = append(out, e)
			continue
		}
		changed = true
		targets := slices.DeleteFunc(slices.Clone(e.Targets.Value), p.is)
		if len(targets) == 0 {
			continue // never written empty: no targets is the whole node
		}
		e.Targets = spec.ValueOf(targets)
		out = append(out, e)
	}
	return out, changed
}
