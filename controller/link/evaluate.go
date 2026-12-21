// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package link

import (
	"maps"
	"slices"
)

// Evaluate judges the links of source on s with the rule [PlanLinks] plans
// by: each binding of the source endpoint's list in list order — a
// unicast binding [Covered] or [Missing] by its target's ACL, [Unread]
// when s carries no ACL for the target, a group binding [Skipped] — and
// then, by ascending target node, each target of an entry of the
// operation's shape for the source node that no binding of any endpoint
// of the source node needs, an [Orphan]. A grant of another shape still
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
		needed := neededPairs(s.Bindings, source.Node, node)
		var seen []pair
		for _, e := range s.ACL[node].Entries {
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
				out = append(out, Finding{Kind: Orphan, Grant: p.grant(source.Node, node)})
			}
		}
	}
	return out
}
