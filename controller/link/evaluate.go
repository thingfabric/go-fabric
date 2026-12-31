// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// Evaluate judges every link and grant s carries with the rule [PlanLinks]
// and [PlanRemoval] plan by.
//
// First the bindings, by ascending source node and endpoint, in list order:
// a unicast binding [Covered] or [Missing] by its target's ACL, [Unread]
// when s carries no ACL for the target, [TargetUnknown] onto a node the
// controller holds no node of, [Local] onto the source's own node; a group
// binding is [Skipped].
//
// Then the grants, by ascending target node, in list order: each target of
// an entry of the operation's shape that no binding of its subject, on any
// endpoint, needs and whose drop leaves every needed pair covered. A binding
// without a cluster that is [Missing] its endpoint-wide grant needs the
// targets of single clusters on that endpoint, which it works through. It is an
// [Orphan] when s knows all the subject's Binding lists, a node without one
// included, [SubjectUnknown] for a subject the controller holds no node of,
// else [SubjectUnread]. A grant of another shape still covers, and is never
// reported; nor is one onto the subject's own node, where a link needs none.
func Evaluate(s State) []Finding {
	var out []Finding
	ev := evaluation{s: s, covers: map[route]*cover{}, needs: map[route]*needs{}}
	nodes := slices.Sorted(maps.Keys(s.Nodes))
	for _, id := range nodes {
		lists := s.Nodes[id].Bindings
		for _, ep := range slices.Sorted(maps.Keys(lists)) {
			for _, b := range lists[ep] {
				l, ok := linkOf(Endpoint{Node: id, Endpoint: ep}, b)
				if !ok {
					out = append(out, Finding{Kind: Skipped, Link: Link{Source: Endpoint{Node: id, Endpoint: ep}}, Binding: b})
					continue
				}
				ev.needsOf(route{id, l.Target.Node}).add(pairOf(l))
				out = append(out, Finding{Kind: ev.judge(l), Link: l, Binding: b})
			}
		}
	}
	for _, id := range nodes {
		if acl := s.Nodes[id].ACL; acl != nil {
			out = ev.appendUnneeded(out, id, *acl)
		}
	}
	return out
}

// route is a source node and the node its bindings point at.
type route struct{ source, target datatype.NodeID }

// evaluation is one [Evaluate]: what the state's lists say per route, each list
// read once for it.
type evaluation struct {
	s      State
	covers map[route]*cover
	needs  map[route]*needs
}

// coverOf is what the ACL of r's target, which s has, grants r's source.
func (ev *evaluation) coverOf(r route) *cover {
	c := ev.covers[r]
	if c == nil {
		c = coverOf(ev.s.Nodes[r.target].ACL.Entries, r.source)
		ev.covers[r] = c
	}
	return c
}

// needsOf are the needs of r's bindings met so far.
func (ev *evaluation) needsOf(r route) *needs {
	n := ev.needs[r]
	if n == nil {
		n = newNeeds()
		ev.needs[r] = n
	}
	return n
}

// judge is the kind of a unicast binding's finding.
func (ev *evaluation) judge(l Link) FindingKind {
	switch t := ev.s.Nodes[l.Target.Node]; {
	case l.Target.Node == l.Source.Node:
		return Local
	case t.Unknown:
		return TargetUnknown
	case t.ACL == nil:
		return Unread
	case ev.coverOf(route{l.Source.Node, l.Target.Node}).covers(pairOf(l)):
		return Covered
	}
	return Missing
}

// appendUnneeded appends the findings of the grants on node that nothing the
// state knows of needs. It runs once every binding's need is known.
func (ev *evaluation) appendUnneeded(out []Finding, node datatype.NodeID, acl NodeACL) []Finding {
	seen := map[need]struct{}{}
	for _, e := range acl.Entries {
		subject, ok := subjectOf(e)
		if !ok || subject == node {
			continue
		}
		st, known := ev.s.Nodes[subject]
		kind := Orphan
		switch {
		case st.Unknown:
			kind = SubjectUnknown
		case !known || st.Bindings == nil || len(st.UnreadBindings) > 0:
			kind = SubjectUnread
		}
		r := route{subject, node}
		bound := ev.needs[r] // nil: no binding of the subject points here
		for _, t := range e.Targets.Value {
			n := need{subject, pair{endpoint: t.Endpoint.Value, all: t.Cluster.Null}}
			if !t.Cluster.Null {
				n.cluster = t.Cluster.Value
			}
			if has(seen, n) {
				continue
			}
			seen[n] = struct{}{}
			if bound != nil && bound.restOn(n.pair, ev.coverOf(r)) {
				continue // a binding works through it
			}
			out = append(out, Finding{Kind: kind, Grant: n.on(node)})
		}
	}
	return out
}
