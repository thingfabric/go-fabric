// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/aclrule"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// plainCovered is the covering rule entry by entry: the device's own for a
// cluster (aclrule.CASEGrant), and for a whole endpoint an entry without targets
// or a target that names neither a cluster nor another endpoint.
func plainCovered(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, p pair) bool {
	return slices.ContainsFunc(entries, func(e acldef.AccessControlEntryStruct) bool {
		ce := contract.ACLEntry{Privilege: datatype.Privilege(e.Privilege), AuthMode: datatype.AuthMode(e.AuthMode), Subjects: e.Subjects.Value}
		for _, t := range e.Targets.Value {
			var ct contract.ACLTarget
			if !t.Cluster.Null {
				ct.Cluster = &t.Cluster.Value
			}
			if !t.Endpoint.Null {
				ct.Endpoint = &t.Endpoint.Value
			}
			if !t.DeviceType.Null {
				ct.DeviceType = &t.DeviceType.Value
			}
			ce.Targets = append(ce.Targets, ct)
		}
		if p.all {
			ce.Targets = slices.DeleteFunc(ce.Targets, func(t contract.ACLTarget) bool { return t.Cluster != nil })
			if len(ce.Targets) == 0 && len(e.Targets.Value) > 0 {
				return false
			}
		}
		none := func(datatype.DeviceTypeID) bool { return false }
		return aclrule.CASEGrant(ce, source, nil, p.endpoint, p.cluster, none).Grants(datatype.PrivilegeOperate)
	})
}

// plainNeeded is the rule of a drop as it is worded: a grant is needed when a
// binding names it, when a binding without a cluster and without an
// endpoint-wide grant reaches its cluster through it, or when a covered need is
// not covered without it.
func plainNeeded(entries []acldef.AccessControlEntryStruct, n need, keep []need) bool {
	wide := need{n.subject, pair{endpoint: n.endpoint, all: true}}
	if slices.Contains(keep, n) || !n.all && slices.Contains(keep, wide) && !plainCovered(entries, n.subject, wide.pair) {
		return true
	}
	rest, _ := withoutTarget(entries, n.subject, n.pair)
	return slices.ContainsFunc(keep, func(k need) bool {
		return plainCovered(entries, k.subject, k.pair) && !plainCovered(rest, k.subject, k.pair)
	})
}

// plainEvaluate is [Evaluate] of the grants, each judged by itself.
func plainEvaluate(s State, nodes []datatype.NodeID) []Finding {
	var out []Finding
	for _, node := range nodes {
		var seen []need
		entries := s.Nodes[node].ACL.Entries
		for _, e := range entries {
			subject, ok := subjectOf(e)
			if !ok || subject == node {
				continue
			}
			st, known := s.Nodes[subject]
			kind := Orphan
			if !known || st.Bindings == nil {
				kind = SubjectUnread
			}
			for _, t := range e.Targets.Value {
				n := need{subject, pair{endpoint: t.Endpoint.Value, cluster: t.Cluster.Value, all: t.Cluster.Null}}
				if slices.Contains(seen, n) {
					continue
				}
				seen = append(seen, n)
				if !plainNeeded(entries, n, neededBy(st.Bindings, subject, node)) {
					out = append(out, Finding{Kind: kind, Grant: n.on(node)})
				}
			}
		}
	}
	return out
}

// TestEvaluateIsTheRule: over states of every mixture of entry shapes and
// bindings, [Evaluate] says of each binding and each grant, in the same order,
// what the rule says of it alone; and a drop is refused by the same rule.
func TestEvaluateIsTheRule(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	nodes := []datatype.NodeID{1, 2, 3}
	pick := func(n int) bool { return r.IntN(n) == 0 }
	target := func() acldef.AccessControlTargetStruct {
		t := acldef.AccessControlTargetStruct{
			Cluster: spec.ValueOf(datatype.ClusterID(r.Uint32N(3))), Endpoint: spec.ValueOf(datatype.EndpointNumber(r.UintN(2))), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
		}
		if pick(3) {
			t.Cluster = spec.NullOf[datatype.ClusterID]()
		}
		if pick(12) {
			t.Endpoint = spec.NullOf[datatype.EndpointNumber]()
		}
		if pick(12) {
			t.DeviceType = spec.ValueOf(datatype.DeviceTypeID(0x100))
		}
		return t
	}
	entry := func() acldef.AccessControlEntryStruct {
		e := acldef.AccessControlEntryStruct{Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase}
		if pick(4) {
			e.Privilege = acldef.AccessControlEntryPrivilegeEnum(1 + r.UintN(5))
		}
		if pick(10) {
			e.AuthMode = acldef.AccessControlEntryAuthModeGroup
		}
		subjects := make([]uint64, 1+r.IntN(8)/7)
		for i := range subjects {
			subjects[i] = 1 + r.Uint64N(4) // 4 is no node of the state
		}
		if e.Subjects = spec.ValueOf(subjects); pick(12) {
			e.Subjects = spec.NullOf[[]uint64]()
		}
		targets := make([]acldef.AccessControlTargetStruct, r.IntN(5))
		for i := range targets {
			targets[i] = target()
		}
		if e.Targets = spec.ValueOf(targets); pick(12) {
			e.Targets = spec.NullOf[[]acldef.AccessControlTargetStruct]()
		}
		return e
	}
	kinds := map[FindingKind]int{}
	for range 20_000 {
		s := State{Nodes: map[datatype.NodeID]NodeState{}}
		for _, id := range nodes {
			n := NodeState{ACL: &NodeACL{}}
			for range r.IntN(4) {
				n.ACL.Entries = append(n.ACL.Entries, entry())
			}
			if !pick(5) {
				n.Bindings = map[datatype.EndpointNumber][]bindingdef.TargetStruct{}
				for ep := range datatype.EndpointNumber(2) {
					for range r.IntN(4) {
						b := bindingdef.TargetStruct{Node: &nodes[r.IntN(len(nodes))], Endpoint: new(datatype.EndpointNumber(r.UintN(2)))}
						if !pick(3) {
							b.Cluster = new(datatype.ClusterID(r.Uint32N(3)))
						}
						n.Bindings[ep] = append(n.Bindings[ep], b)
					}
				}
			}
			s.Nodes[id] = n
		}
		got := Evaluate(s)
		bindings := slices.IndexFunc(got, func(f Finding) bool { return f.Binding.Node == nil })
		if bindings < 0 {
			bindings = len(got)
		}
		for _, f := range got[:bindings] {
			kinds[f.Kind]++
			if want := plainCovered(s.Nodes[f.Link.Target.Node].ACL.Entries, f.Link.Source.Node, pairOf(f.Link)); f.Kind != Local && (f.Kind == Covered) != want {
				t.Fatalf("%+v: covered %v, state %+v", f, want, s)
			}
		}
		grants := plainEvaluate(s, nodes)
		if !reflect.DeepEqual(slices.Clone(got[bindings:]), grants) && len(got[bindings:])+len(grants) > 0 {
			t.Fatalf("grants %+v, want %+v, state %+v", got[bindings:], grants, s)
		}
		for _, f := range grants {
			kinds[f.Kind]++
		}
		// Needs of several subjects at once, as a removal hands them over.
		acl := s.Nodes[1].ACL.Entries
		keep := slices.Concat(neededBy(s.Nodes[2].Bindings, 2, 1), neededBy(s.Nodes[3].Bindings, 3, 1))
		for _, e := range acl {
			if subject, ok := subjectOf(e); ok {
				for _, tg := range e.Targets.Value {
					n := need{subject, pair{endpoint: tg.Endpoint.Value, cluster: tg.Cluster.Value, all: tg.Cluster.Null}}
					if _, d := dropOne(acl, n, keep); (d == dropNeeded) != plainNeeded(acl, n, keep) {
						t.Fatalf("drop of %+v: %v, entries %+v, keep %+v", n, d, acl, keep)
					}
				}
			}
		}
	}
	for _, k := range []FindingKind{Covered, Missing, Orphan, SubjectUnread} {
		if kinds[k] == 0 {
			t.Errorf("no finding of kind %v was compared", k)
		}
	}
}

// The sizes of the benchmarks are of the order of what the quota of a node's
// image admits.

func BenchmarkMatchClusters(b *testing.B) {
	ids := make([]datatype.ClusterID, 100_000)
	for i := range ids {
		ids[i] = datatype.ClusterID(len(ids) - i) //nolint:gosec // below the length
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := MatchClusters(versiontest.Profile(), ids, ids); len(got) != len(ids) {
			b.Fatal(len(got))
		}
	}
}

// BenchmarkEvaluate: an ACL of many targets for a subject with as many
// bindings, half of which the targets cover; and one of many entries.
func BenchmarkEvaluate(b *testing.B) {
	const size = 30_000
	targets := make([]acldef.AccessControlTargetStruct, size)
	bindings := make([]bindingdef.TargetStruct, size)
	entries := make([]acldef.AccessControlEntryStruct, size)
	node := datatype.NodeID(2)
	entry := func(subject uint64, ts ...acldef.AccessControlTargetStruct) acldef.AccessControlEntryStruct {
		return acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{subject}), Targets: spec.ValueOf(ts),
		}
	}
	for i := range datatype.ClusterID(size) {
		targets[i] = pair{endpoint: 1, cluster: i}.target()
		bindings[i] = bindingdef.TargetStruct{Node: &node, Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(i + size/2)}
		entries[i] = entry(1, targets[i])
	}
	for name, acl := range map[string][]acldef.AccessControlEntryStruct{"targets": {entry(1, targets...)}, "entries": entries} {
		s := State{Nodes: map[datatype.NodeID]NodeState{
			1: {Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{1: bindings}}, node: {ACL: &NodeACL{Entries: acl}},
		}}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := Evaluate(s); len(got) != size+size/2 {
					b.Fatal(len(got))
				}
			}
		})
	}
}
