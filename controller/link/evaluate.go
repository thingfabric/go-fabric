// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"maps"
	"slices"
)

// Evaluate judges the links of source on s with the rule [PlanLinks] plans
// by: each binding of the source endpoint's list in list order — a
// unicast binding [Covered] or [Missing] by its target's ACL, [Unread]
// when s carries no ACL for the target, [Local] onto the source's own
// node, a group binding [Skipped] — and then, by ascending target node
// other than the source's own, each target of an entry of the operation's
// shape for the source node that no binding of any endpoint of the source
// node needs and whose drop leaves every needed pair covered — the grant
// [PlanRemoval] drops — an [Orphan]. A grant of another shape still
// covers, and is never reported an orphan.
func Evaluate(s State, source Endpoint) []Finding {
	var out []Finding
	for _, b := range s.Bindings[source.Endpoint] {
		l, ok := linkOf(source, b)
		if !ok {
			out = append(out, Finding{Kind: Skipped, Binding: b})
			continue
		}
		f := Finding{Link: l, Binding: b}
		switch acl, read := s.ACL[l.Target.Node]; {
		case l.Target.Node == source.Node:
			f.Kind = Local
		case !read:
			f.Kind = Unread
		case covered(acl.Entries, source.Node, pairOf(l)):
			f.Kind = Covered
		default:
			f.Kind = Missing
		}
		out = append(out, f)
	}
	for _, node := range slices.Sorted(maps.Keys(s.ACL)) {
		if node == source.Node {
			continue // a same-node link needs no grant: nothing to judge
		}
		entries := s.ACL[node].Entries
		needed := neededPairs(s.Bindings, source.Node, node)
		var seen []pair
		for _, e := range entries {
			if !editable(e, source.Node) {
				continue
			}
			for _, t := range e.Targets.Value {
				p := pair{endpoint: t.Endpoint.Value, all: t.Cluster.Null}
				if !t.Cluster.Null {
					p.cluster = t.Cluster.Value
				}
				if slices.Contains(needed, p) || slices.Contains(seen, p) {
					continue
				}
				seen = append(seen, p)
				if candidate, _ := withoutTarget(entries, source.Node, p); !keepsCovered(entries, candidate, source.Node, needed) {
					continue // a needed pair rests on it
				}
				out = append(out, Finding{Kind: Orphan, Grant: p.grant(source.Node, node)})
			}
		}
	}
	return out
}
