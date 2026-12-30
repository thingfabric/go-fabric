// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func bindTo(node datatype.NodeID, ep datatype.EndpointNumber, cluster *datatype.ClusterID) bindingdef.TargetStruct {
	return bindingdef.TargetStruct{Node: &node, Endpoint: &ep, Cluster: cluster}
}

func operate(subject datatype.NodeID, targets ...acldef.AccessControlTargetStruct) acldef.AccessControlEntryStruct {
	return entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(subject)}, targets...)
}

func linksTo(target link.Endpoint, clusters ...*datatype.ClusterID) []link.Link {
	out := make([]link.Link, 0, len(clusters))
	for _, c := range clusters {
		out = append(out, link.Link{Source: source, Target: target, Cluster: c})
	}
	return out
}

func mustRemove(t *testing.T, s link.State, r link.Removal) link.Plan {
	t.Helper()
	p, err := link.PlanRemoval(s, r)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func kindsOf(f []link.Finding) []link.FindingKind {
	out := make([]link.FindingKind, 0, len(f))
	for _, x := range f {
		out = append(out, x.Kind)
	}
	return out
}

// TestPlanRemovalOfSeveralLinks: the links of a source go in one plan, their
// grants judged once against what stays — a grant two of them share goes
// with both, and stays with a third that rests on it.
func TestPlanRemovalOfSeveralLinks(t *testing.T) {
	t.Parallel()
	before := state(nil, administer())
	s := applied(t, before, mustPlan(t, before, request(onOff, level, color, scene)))
	all := link.Removal{Links: linksTo(light, ptr(onOff), ptr(level), ptr(color), ptr(scene))}
	p := mustRemove(t, s, all)
	if len(p.RemovedBindings) != 4 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 4 {
		t.Fatalf("plan %+v, want four bindings and four grants on one node", p)
	}
	after := applied(t, s, p)
	if len(bindingsOf(after)) != 0 || !reflect.DeepEqual(entriesOf(after, lightNode), entriesOf(before, lightNode)) {
		t.Errorf("after the removal %+v, want the lists as they were", after)
	}
	if again := mustRemove(t, after, all); !again.Empty() {
		t.Errorf("the removal again plans %+v, want nothing", again)
	}

	// OnOff and Level share the endpoint-wide grant.
	shared := []bindingdef.TargetStruct{bindTo(lightNode, 1, ptr(onOff)), bindTo(lightNode, 1, ptr(level))}
	wide := state(shared, administer(), operate(switchNode, target(1, nil)))
	p = mustRemove(t, wide, link.Removal{Links: linksTo(light, ptr(onOff))})
	if len(p.RemovedBindings) != 1 || len(p.ACL) != 0 {
		t.Errorf("one of two links on a shared grant: %+v, want its binding only", p)
	}
	p = mustRemove(t, wide, link.Removal{Links: linksTo(light, ptr(onOff), ptr(level))})
	if len(p.RemovedBindings) != 2 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 || p.ACL[0].Removed[0].Cluster != nil {
		t.Errorf("both links on a shared grant: %+v, want the endpoint-wide grant gone with them", p)
	}

	second := link.Link{Source: link.Endpoint{Node: switchNode, Endpoint: 2}, Target: light, Cluster: ptr(level)}
	if _, err := link.PlanRemoval(wide, link.Removal{Links: append(linksTo(light, ptr(onOff)), second)}); !errors.Is(err, link.ErrSeveralSources) {
		t.Errorf("links of two source endpoints: %v, want ErrSeveralSources", err)
	}
	if p, err := link.PlanRemoval(wide, link.Removal{}); err != nil || !p.Empty() || !p.Removal() {
		t.Errorf("a removal of nothing: %+v %v, want an empty removal", p, err)
	}
}

// TestPlanRemovalOfAnUnknownTarget: the binding onto a node the controller
// does not hold goes, beside a link onto one it holds, and the plan names
// the node whose ACL could not be looked at. A node merely not read is
// refused.
func TestPlanRemovalOfAnUnknownTarget(t *testing.T) {
	t.Parallel()
	gone := link.Endpoint{Node: goneNode, Endpoint: 1}
	s := state([]bindingdef.TargetStruct{bindTo(goneNode, 1, ptr(onOff)), bindTo(lightNode, 1, ptr(onOff))}, administer(), operate(switchNode, target(1, ptr(onOff))))
	links := append(linksTo(gone, ptr(onOff)), linksTo(light, ptr(onOff))...)
	if _, err := link.PlanRemoval(s, link.Removal{Links: links}); !errors.Is(err, link.ErrNotRead) {
		t.Fatalf("a target not read: %v, want ErrNotRead", err)
	}
	s.Nodes[goneNode] = link.NodeState{Unknown: true}
	if got, want := kindsOf(link.Evaluate(s)), []link.FindingKind{link.TargetUnknown, link.Covered}; !reflect.DeepEqual(got, want) {
		t.Errorf("findings %v, want %v", got, want)
	}
	p := mustRemove(t, s, link.Removal{Links: links})
	if len(p.RemovedBindings) != 2 || len(p.ACL) != 1 || p.ACL[0].Node != lightNode || !reflect.DeepEqual(p.UnknownTargets, []datatype.NodeID{goneNode}) {
		t.Errorf("plan %+v, want both bindings, the light's grant, and the unknown target named", p)
	}
	if _, err := link.PlanRemoval(s, link.Removal{Grants: []link.Grant{{Subject: switchNode, Target: gone}}}); !errors.Is(err, link.ErrUnknownNode) {
		t.Errorf("a grant on an unknown node: %v, want ErrUnknownNode", err)
	}
}

// TestPlanRemovalOfGrants: grants go without a binding — of a subject the
// controller does not hold, and of one without a Binding list — in one plan;
// every other entry stays as it is, a grant a binding rests on is refused,
// and so is one whose subject's lists are not all known.
func TestPlanRemovalOfGrants(t *testing.T) {
	t.Parallel()
	const tag = datatype.NodeID(0xFFFF_FFFD_0001_0001)
	keep := []acldef.AccessControlEntryStruct{
		administer(),
		entry(acldef.AccessControlEntryPrivilegeManage, []uint64{uint64(goneNode)}, target(1, ptr(onOff))),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(goneNode), 0x44}, target(1, ptr(onOff))),
		operate(tag, target(1, ptr(onOff))),
		operate(switchNode, target(1, ptr(onOff))),
	}
	s := state([]bindingdef.TargetStruct{bindTo(lightNode, 1, ptr(onOff))},
		append(slices.Clone(keep), operate(goneNode, target(1, ptr(onOff)), target(2, nil)), operate(otherNode, target(1, ptr(level))), operate(0x55, target(1, ptr(level))))...)
	s.Nodes[goneNode] = link.NodeState{Unknown: true}
	s.Nodes[otherNode] = link.NodeState{Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{}}

	f := link.Evaluate(s)
	if got, want := kindsOf(f), []link.FindingKind{link.Covered, link.SubjectUnknown, link.SubjectUnknown, link.Orphan, link.SubjectUnread}; !reflect.DeepEqual(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
	var grants []link.Grant
	for _, x := range f {
		if x.Kind == link.SubjectUnknown || x.Kind == link.Orphan {
			grants = append(grants, x.Grant)
		}
	}
	p := mustRemove(t, s, link.Removal{Grants: grants})
	if p.Source != (link.Endpoint{}) || len(p.RemovedBindings) != 0 || len(p.ACL) != 1 || !reflect.DeepEqual(p.ACL[0].Removed, grants) {
		t.Fatalf("plan %+v, want the three grants and no binding", p)
	}
	if want := append(slices.Clone(keep), operate(0x55, target(1, ptr(level)))); !reflect.DeepEqual(p.ACL[0].Entries, want) {
		t.Errorf("entries %+v, want %+v", p.ACL[0].Entries, want)
	}

	pairOn := func(subject datatype.NodeID) []link.Grant {
		return []link.Grant{{Subject: subject, Target: light, Cluster: ptr(onOff)}}
	}
	// Grants of another shape name the same pair: nothing is planned.
	others := state(nil, keep[:4]...)
	others.Nodes[goneNode], others.Nodes[tag] = link.NodeState{Unknown: true}, link.NodeState{Unknown: true}
	for _, subject := range []datatype.NodeID{goneNode, tag} {
		if p := mustRemove(t, others, link.Removal{Grants: pairOn(subject)}); !p.Empty() {
			t.Errorf("subject 0x%X, no grant of the operation's shape: %+v, want nothing", uint64(subject), p)
		}
	}
	if _, err := link.PlanRemoval(s, link.Removal{Grants: pairOn(switchNode)}); !errors.Is(err, link.ErrGrantNeeded) {
		t.Errorf("a grant a binding rests on: %v, want ErrGrantNeeded", err)
	}
	if p := mustRemove(t, s, link.Removal{Links: linksTo(light, ptr(onOff)), Grants: pairOn(switchNode)}); len(p.RemovedBindings) != 1 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 {
		t.Errorf("the grant with its link: %+v, want both gone", p)
	}
	unread := link.Removal{Grants: []link.Grant{{Subject: 0x55, Target: light, Cluster: ptr(level)}}}
	if _, err := link.PlanRemoval(s, unread); !errors.Is(err, link.ErrNotRead) {
		t.Errorf("a subject not read: %v, want ErrNotRead", err)
	}
	s.Nodes[0x55] = link.NodeState{Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{1: nil}, UnreadBindings: []datatype.EndpointNumber{2}}
	if _, err := link.PlanRemoval(s, unread); !errors.Is(err, link.ErrNotRead) {
		t.Errorf("a subject with a list not read: %v, want ErrNotRead", err)
	}
	if f := link.Evaluate(s); f[len(f)-1].Kind != link.SubjectUnread {
		t.Errorf("findings %v, want the grant SubjectUnread at the end", kindsOf(f))
	}
}

// TestQueries: a request and a removal name what their plans need, each node
// once, and no ACL for a same-node link.
func TestQueries(t *testing.T) {
	t.Parallel()
	own := link.Endpoint{Node: switchNode, Endpoint: 2}
	req := link.Request{Source: source, Targets: []link.Target{{Endpoint: light}, {Endpoint: own}, {Endpoint: light}}}
	if got, want := req.Query(), (link.Query{Bindings: []datatype.NodeID{switchNode}, ACLs: []datatype.NodeID{lightNode}}); !reflect.DeepEqual(got, want) {
		t.Errorf("request: %+v, want %+v", got, want)
	}
	rem := link.Removal{
		Links:  append(linksTo(light, ptr(onOff), ptr(level)), linksTo(own, ptr(onOff))...),
		Grants: []link.Grant{{Subject: goneNode, Target: light}, {Subject: switchNode, Target: link.Endpoint{Node: otherNode, Endpoint: 1}}},
	}
	if got, want := rem.Query(), (link.Query{Bindings: []datatype.NodeID{switchNode, goneNode}, ACLs: []datatype.NodeID{lightNode, otherNode}}); !reflect.DeepEqual(got, want) {
		t.Errorf("removal: %+v, want %+v", got, want)
	}
}

// TestMatchClusters: the clusters both sides have are matched; proposed are
// the application clusters a client takes its peers for from Bindings, not
// Identify, Groups, a provider cluster that is not bindable or one the
// schema does not know.
func TestMatchClusters(t *testing.T) {
	t.Parallel()
	const identify, groups, otaProvider, vendor = datatype.ClusterID(0x0003), datatype.ClusterID(0x0004), datatype.ClusterID(0x0029), datatype.ClusterID(0xFFF1_FC01)
	got := link.MatchClusters(
		versiontest.Profile(),
		[]datatype.ClusterID{vendor, level, onOff, identify, groups, color, otaProvider, onOff},
		[]datatype.ClusterID{identify, groups, onOff, level, scene, otaProvider, vendor},
	)
	want := []link.ClusterMatch{{identify, false}, {groups, false}, {onOff, true}, {level, true}, {otaProvider, false}, {vendor, false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("matches %+v, want %+v", got, want)
	}
	if got := link.MatchClusters(versiontest.Profile(), []datatype.ClusterID{color}, []datatype.ClusterID{onOff}); len(got) != 0 {
		t.Errorf("nothing in common: %+v", got)
	}
}
