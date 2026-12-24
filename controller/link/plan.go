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

// need is a pair a subject needs on a target node.
type need struct {
	subject datatype.NodeID
	pair
}

func needOf(g Grant) need {
	return need{subject: g.Subject, pair: pairOf(Link{Target: g.Target, Cluster: g.Cluster})}
}

func (n need) on(node datatype.NodeID) Grant { return n.grant(n.subject, node) }

// intent is what one target node's ACL write recomputes on the fresh
// read, with the node's limits: the needs to grant (creation), or those to
// drop while every one of keep stays covered (removal) — drop are the
// removed links', which stay where they are still needed, grants those the
// caller named, which must not be.
type intent struct {
	ensure       []need
	drop, grants []need
	keep         []need
	limits       Limits
}

// bindings is the Binding list of ep; a refusal when s does not have it,
// client.ErrNoList when the endpoint has none.
func (s State) bindings(ep Endpoint) ([]bindingdef.TargetStruct, error) {
	n, ok := s.Nodes[ep.Node]
	switch {
	case ok && n.Unknown:
		return nil, &Refusal{Node: ep.Node, Err: ErrUnknownNode}
	case !ok || n.Bindings == nil || slices.Contains(n.UnreadBindings, ep.Endpoint):
		return nil, &Refusal{Node: ep.Node, Err: ErrNotRead}
	}
	list, ok := n.Bindings[ep.Endpoint]
	if !ok {
		return nil, fmt.Errorf("%w: no Binding list on node 0x%016X endpoint %d", client.ErrNoList, uint64(ep.Node), ep.Endpoint)
	}
	return list, nil
}

// acl is the ACL of a target node, or the refusal.
func (s State) acl(id datatype.NodeID) (NodeACL, error) {
	switch n, ok := s.Nodes[id]; {
	case ok && n.Unknown:
		return NodeACL{}, &Refusal{Node: id, Err: ErrUnknownNode}
	case !ok || n.ACL == nil:
		return NodeACL{}, &Refusal{Node: id, Err: ErrNotRead}
	default:
		return *n.ACL, nil
	}
}

// with is s with list as the Binding list of ep.
func (s State) with(ep Endpoint, list []bindingdef.TargetStruct) State {
	s.Nodes = maps.Clone(s.Nodes)
	n := s.Nodes[ep.Node]
	n.Bindings = maps.Clone(n.Bindings)
	n.Bindings[ep.Endpoint] = list
	s.Nodes[ep.Node] = n
	return s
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
// a node the controller holds no node of ([ErrUnknownNode]) or of which s
// does not carry the lists ([ErrNotRead]), a source endpoint
// without a Binding list (client.ErrNoList), and on a node whose ACL must
// change, unknown limits ([ErrLimitsUnknown]) or more entries than
// AccessControlEntriesPerFabric ([ErrACLEntriesExhausted]), each in a
// [*Refusal].
func PlanLinks(s State, req Request) (Plan, error) {
	source := req.Source
	list, err := s.bindings(source)
	if err != nil {
		return Plan{}, err
	}
	var links []Link
	for _, t := range req.Targets {
		if t.Node != source.Node {
			if _, err := s.acl(t.Node); err != nil {
				return Plan{}, err
			}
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
	p := Plan{Source: source, FromImage: s.FromImage, links: links, intents: map[datatype.NodeID]intent{}}
	p.Bindings, p.AddedBindings = ensureBindings(list, links)
	for _, node := range targetNodes(links) {
		acl, err := s.acl(node)
		if err != nil {
			return Plan{}, err
		}
		in := intent{limits: acl.Limits}
		for _, l := range links {
			if l.Target.Node == node {
				in.ensure = append(in.ensure, need{source.Node, pairOf(l)})
			}
		}
		p.intents[node] = in
		np, err := planNode(acl.Entries, node, in)
		if err != nil {
			return Plan{}, err
		}
		if len(np.Added) > 0 {
			p.ACL = append(p.ACL, np)
		}
	}
	return p, nil
}

// PlanRemoval plans removing the links and the grants of r on s, in one
// step: every link's binding off the source endpoint's list, then on the
// target nodes the grants nothing needs any more, judged once against all
// the bindings that stay.
//
// A link's grant is the target of its pair in an entry of the operation's
// shape, and the endpoint-wide target its binding rested on. It is dropped
// only when no remaining binding of the source node, on any endpoint, needs
// it and every pair still bound toward the node stays covered without it.
// An entry left without targets is deleted rather than written empty: an
// entry without targets grants the whole node. The grant is dropped whether
// or not the binding is on the list, so removing a link again after its
// removal failed half-way finishes it; a removal of what does not stand
// changes nothing. A same-node link removes the binding only, and s needs no
// ACL for the node.
//
// A link onto a node the controller holds no node of ([NodeState].Unknown)
// removes the binding only: the node's ACL cannot be looked at, and the plan
// names it in UnknownTargets.
//
// A grant of r.Grants goes without a binding. One a binding rests on is
// refused ([ErrGrantNeeded]); one whose subject is unknown goes, for nothing
// can tell its need — the caller decides that with what [Evaluate] says. A
// grant of another shape than the operation's is not touched, whatever r
// names.
//
// Refused before any write, beside those: links of several source endpoints
// ([ErrSeveralSources]), a source endpoint without a Binding list
// (client.ErrNoList), a node s does not know enough of ([ErrNotRead]) — of a
// subject whose grant would go every Binding list — and a source, or the
// target of a grant, the controller holds no node of ([ErrUnknownNode]).
func PlanRemoval(s State, r Removal) (Plan, error) {
	p := Plan{FromImage: s.FromImage, removal: &Removal{Links: slices.Clone(r.Links), Grants: slices.Clone(r.Grants)}, intents: map[datatype.NodeID]intent{}}
	after := s
	if len(r.Links) > 0 {
		p.Source = r.Links[0].Source
		for _, l := range r.Links {
			if l.Source != p.Source {
				return Plan{}, &Refusal{Node: l.Source.Node, Err: ErrSeveralSources}
			}
			p.links = appendLink(p.links, l)
		}
		list, err := s.bindings(p.Source)
		if err != nil {
			return Plan{}, err
		}
		p.Bindings, p.RemovedBindings = removeBindings(list, p.links)
		after = s.with(p.Source, p.Bindings)
	}
	p.after = after
	nodes := targetNodes(p.links)
	for _, g := range r.Grants {
		if _, err := s.acl(g.Target.Node); err != nil {
			return Plan{}, err
		}
		nodes = appendNode(nodes, g.Target.Node)
	}
	slices.Sort(nodes)
	for _, node := range nodes {
		if s.Nodes[node].Unknown {
			p.UnknownTargets = append(p.UnknownTargets, node)
			continue
		}
		np, in, err := planDrop(after, p, node)
		if err != nil {
			return Plan{}, err
		}
		p.intents[node] = in
		if len(np.Removed) > 0 {
			p.ACL = append(p.ACL, np)
		}
	}
	return p, nil
}

// planDrop plans what the removal p drops on node; s is the state with p's
// bindings gone.
func planDrop(s State, p Plan, node datatype.NodeID) (NodePlan, intent, error) {
	acl, err := s.acl(node)
	if err != nil {
		return NodePlan{}, intent{}, err
	}
	in := intent{limits: acl.Limits}
	var subjects []datatype.NodeID
	for _, l := range p.links {
		if l.Target.Node == node {
			subjects = appendNode(subjects, l.Source.Node)
		}
	}
	for _, g := range p.removal.Grants {
		if g.Target.Node == node {
			subjects = appendNode(subjects, g.Subject)
			in.grants = append(in.grants, needOf(g))
		}
	}
	for _, id := range subjects {
		n, ok := s.Nodes[id]
		if !ok || (n.Bindings == nil && !n.Unknown) {
			return NodePlan{}, intent{}, &Refusal{Node: id, Err: ErrNotRead}
		}
		in.keep = append(in.keep, neededBy(n.Bindings, id, node)...)
	}
	for _, l := range p.links {
		if l.Target.Node != node {
			continue
		}
		// The pair's own target, then the endpoint-wide one it rested on.
		for _, pr := range []pair{pairOf(l), {endpoint: l.Target.Endpoint, all: true}} {
			if n := (need{l.Source.Node, pr}); !slices.Contains(in.keep, n) && !slices.Contains(in.drop, n) {
				in.drop = append(in.drop, n)
			}
		}
	}
	np, err := planNode(acl.Entries, node, in)
	if err != nil {
		return NodePlan{}, intent{}, err
	}
	for _, g := range np.Removed {
		if len(s.Nodes[g.Subject].UnreadBindings) > 0 {
			return NodePlan{}, intent{}, &Refusal{Node: g.Subject, Err: ErrNotRead}
		}
	}
	return np, in, nil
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

// neededBy are the needs of the source node's unicast bindings toward node,
// over every endpoint's list.
func neededBy(bindings map[datatype.EndpointNumber][]bindingdef.TargetStruct, source, node datatype.NodeID) []need {
	var out []need
	for _, ep := range slices.Sorted(maps.Keys(bindings)) {
		for _, b := range bindings[ep] {
			l, ok := linkOf(Endpoint{Node: source, Endpoint: ep}, b)
			if !ok || l.Target.Node != node {
				continue
			}
			if n := (need{source, pairOf(l)}); !slices.Contains(out, n) {
				out = append(out, n)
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

// removeBindings is list without the bindings of links.
func removeBindings(list []bindingdef.TargetStruct, links []Link) (out, removed []bindingdef.TargetStruct) {
	for _, have := range list {
		if slices.ContainsFunc(links, func(l Link) bool { return sameBinding(have, bindingOf(l)) }) {
			removed = append(removed, have)
			continue
		}
		out = append(out, have)
	}
	return out, removed
}

// editable reports an entry of the operation's shape for source.
func editable(e acldef.AccessControlEntryStruct, source datatype.NodeID) bool {
	subject, ok := subjectOf(e)
	return ok && subject == source
}

// subjectOf is the subject of an entry of the operation's shape: Operate,
// CASE, one node the only subject, no AuxiliaryType, and at least one
// target, each with an endpoint and without a device type. False is an entry
// of another shape, one whose subject is no node id (a CASE Authenticated
// Tag) included.
func subjectOf(e acldef.AccessControlEntryStruct) (datatype.NodeID, bool) {
	if e.Privilege != acldef.AccessControlEntryPrivilegeOperate || e.AuthMode != acldef.AccessControlEntryAuthModeCase || e.AuxiliaryType != nil {
		return 0, false
	}
	if e.Subjects.Null || len(e.Subjects.Value) != 1 || e.Targets.Null || len(e.Targets.Value) == 0 {
		return 0, false
	}
	for _, t := range e.Targets.Value {
		if t.Endpoint.Null || !t.DeviceType.Null {
			return 0, false
		}
	}
	id := datatype.NodeID(e.Subjects.Value[0])
	return id, id.IsOperational()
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
func planNode(entries []acldef.AccessControlEntryStruct, node datatype.NodeID, in intent) (NodePlan, error) {
	np := NodePlan{Node: node}
	if len(in.ensure) > 0 {
		out, added, err := ensureGrants(entries, node, in.ensure, in.limits)
		if err != nil {
			return NodePlan{}, err
		}
		np.Entries = out
		for _, n := range added {
			np.Added = append(np.Added, n.on(node))
		}
		return np, nil
	}
	out, removed, err := dropGrants(entries, node, in)
	if err != nil {
		return NodePlan{}, err
	}
	np.Entries = out
	for _, n := range removed {
		np.Removed = append(np.Removed, n.on(node))
	}
	return np, nil
}

// ensureGrants adds a target for every need of want that entries do not
// cover: into the first entry of the operation's shape for the subject with
// room for targets, else into a new one.
func ensureGrants(entries []acldef.AccessControlEntryStruct, node datatype.NodeID, want []need, limits Limits) (out []acldef.AccessControlEntryStruct, added []need, err error) {
	for _, p := range want {
		if !covered(entries, p.subject, p.pair) && !slices.Contains(added, p) {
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
			if editable(out[i], p.subject) && len(out[i].Targets.Value) < room {
				out[i].Targets = spec.ValueOf(append(slices.Clone(out[i].Targets.Value), p.target()))
				placed = true
				break
			}
		}
		if !placed {
			out = append(out, acldef.AccessControlEntryStruct{
				Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
				Subjects: spec.ValueOf([]uint64{uint64(p.subject)}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{p.target()}),
			})
		}
	}
	if len(out) > int(limits.EntriesPerFabric) {
		return nil, nil, &Refusal{Node: node, Needed: len(out), Limit: int(limits.EntriesPerFabric), Err: ErrACLEntriesExhausted}
	}
	return out, added, nil
}

// dropGrants removes the targets of in.drop and in.grants from the entries
// of the operation's shape for their subjects, as long as none of in.keep
// covered before is left uncovered by it; an entry left without targets is
// deleted. One of in.grants that is needed is a refusal.
func dropGrants(entries []acldef.AccessControlEntryStruct, node datatype.NodeID, in intent) (out []acldef.AccessControlEntryStruct, removed []need, err error) {
	out = entries
	for i, n := range slices.Concat(in.drop, in.grants) {
		switch rest, d := dropOne(out, n, in.keep); {
		case d == dropDone:
			out = rest
			removed = append(removed, n)
		case d == dropNeeded && i >= len(in.drop):
			return nil, nil, &Refusal{Node: node, Err: ErrGrantNeeded}
		}
	}
	return out, removed, nil
}

// dropResult is what became of one grant to drop.
type dropResult uint8

const (
	dropAbsent dropResult = iota // no entry of the operation's shape has it
	dropNeeded                   // one of keep works through it
	dropDone
)

// dropOne is entries without the target of n in the entries of the
// operation's shape for its subject, unless one of keep needs it.
func dropOne(entries []acldef.AccessControlEntryStruct, n need, keep []need) ([]acldef.AccessControlEntryStruct, dropResult) {
	rest, changed := withoutTarget(entries, n.subject, n.pair)
	switch {
	case !changed:
		return entries, dropAbsent
	case slices.Contains(keep, n) || worksThrough(entries, n, keep) || !keepsCovered(entries, rest, keep):
		return entries, dropNeeded
	}
	return rest, dropDone
}

// worksThrough reports a binding without a cluster in keep that no
// endpoint-wide grant covers: it reaches the clusters granted one by one, n
// among them.
func worksThrough(entries []acldef.AccessControlEntryStruct, n need, keep []need) bool {
	if n.all {
		return false
	}
	wide := need{n.subject, pair{endpoint: n.endpoint, all: true}}
	return slices.Contains(keep, wide) && !covered(entries, wide.subject, wide.pair)
}

// keepsCovered reports whether every need of keep covered on before is
// still covered on after, the check a drop of a grant must pass. One
// already uncovered on before blocks nothing: no drop can take from it a
// grant it does not have, and refusing for it would keep every grant the
// drop was meant to withdraw.
func keepsCovered(before, after []acldef.AccessControlEntryStruct, keep []need) bool {
	return !slices.ContainsFunc(keep, func(k need) bool {
		return covered(before, k.subject, k.pair) && !covered(after, k.subject, k.pair)
	})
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
