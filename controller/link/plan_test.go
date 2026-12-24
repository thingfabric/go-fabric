// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
)

const (
	switchNode = datatype.NodeID(0x11)
	lightNode  = datatype.NodeID(0x22)
	otherNode  = datatype.NodeID(0x33)
	adminNode  = datatype.NodeID(0x1)
	goneNode   = datatype.NodeID(0x99) // the controller holds no such node

	onOff = datatype.ClusterID(0x0006)
	level = datatype.ClusterID(0x0008)
	color = datatype.ClusterID(0x0300)
	scene = datatype.ClusterID(0x0062)
)

var (
	source = link.Endpoint{Node: switchNode, Endpoint: 1}
	light  = link.Endpoint{Node: lightNode, Endpoint: 1}
	minima = link.Limits{SubjectsPerEntry: 4, TargetsPerEntry: 3, EntriesPerFabric: 4}
)

func administer() acldef.AccessControlEntryStruct {
	return acldef.AccessControlEntryStruct{
		Privilege: acldef.AccessControlEntryPrivilegeAdminister, AuthMode: acldef.AccessControlEntryAuthModeCase,
		Subjects: spec.ValueOf([]uint64{uint64(adminNode)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1,
	}
}

func target(ep datatype.EndpointNumber, cluster *datatype.ClusterID) acldef.AccessControlTargetStruct {
	t := acldef.AccessControlTargetStruct{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.ValueOf(ep), DeviceType: spec.NullOf[datatype.DeviceTypeID]()}
	if cluster != nil {
		t.Cluster = spec.ValueOf(*cluster)
	}
	return t
}

func entry(priv acldef.AccessControlEntryPrivilegeEnum, subjects []uint64, targets ...acldef.AccessControlTargetStruct) acldef.AccessControlEntryStruct {
	e := acldef.AccessControlEntryStruct{Privilege: priv, AuthMode: acldef.AccessControlEntryAuthModeCase, FabricIndex: 1}
	e.Subjects = spec.ValueOf(subjects)
	if subjects == nil {
		e.Subjects = spec.NullOf[[]uint64]()
	}
	e.Targets = spec.ValueOf(targets)
	if targets == nil {
		e.Targets = spec.NullOf[[]acldef.AccessControlTargetStruct]()
	}
	return e
}

func ptr[T any](v T) *T { return &v }

func state(bindings []bindingdef.TargetStruct, acl ...acldef.AccessControlEntryStruct) link.State {
	return link.State{Nodes: map[datatype.NodeID]link.NodeState{
		switchNode: {Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{source.Endpoint: bindings}},
		lightNode:  {ACL: &link.NodeACL{Entries: acl, Limits: minima}},
	}}
}

// bindingsOf is the source endpoint's list, entriesOf a node's ACL.
func bindingsOf(s link.State) []bindingdef.TargetStruct {
	return s.Nodes[source.Node].Bindings[source.Endpoint]
}

func entriesOf(s link.State, node datatype.NodeID) []acldef.AccessControlEntryStruct {
	return s.Nodes[node].ACL.Entries
}

// setBindings and setACL put a list into s.
func setBindings(s link.State, ep link.Endpoint, list []bindingdef.TargetStruct) {
	n := s.Nodes[ep.Node]
	n.Bindings = maps.Clone(n.Bindings)
	if n.Bindings == nil {
		n.Bindings = map[datatype.EndpointNumber][]bindingdef.TargetStruct{}
	}
	n.Bindings[ep.Endpoint] = list
	s.Nodes[ep.Node] = n
}

func setACL(s link.State, node datatype.NodeID, limits link.Limits, entries ...acldef.AccessControlEntryStruct) {
	n := s.Nodes[node]
	n.ACL = &link.NodeACL{Entries: entries, Limits: limits}
	s.Nodes[node] = n
}

func one(l link.Link) link.Removal { return link.Removal{Links: []link.Link{l}} }

func request(clusters ...datatype.ClusterID) link.Request {
	return link.Request{Source: source, Targets: []link.Target{{Endpoint: light, Clusters: clusters}}}
}

// applied is s with p's lists in place, as a successful apply leaves the
// nodes.
func applied(t *testing.T, s link.State, p link.Plan) link.State {
	t.Helper()
	out := link.State{Nodes: maps.Clone(s.Nodes)}
	if len(p.AddedBindings)+len(p.RemovedBindings) > 0 {
		setBindings(out, p.Source, p.Bindings)
	}
	for _, np := range p.ACL {
		for _, e := range np.Entries {
			if !e.Targets.Null && len(e.Targets.Value) == 0 {
				t.Fatalf("node 0x%X: an entry planned with empty targets: %+v", np.Node, e)
			}
		}
		setACL(out, np.Node, out.Nodes[np.Node].ACL.Limits, np.Entries...)
	}
	return out
}

func mustPlan(t *testing.T, s link.State, req link.Request) link.Plan {
	t.Helper()
	p, err := link.PlanLinks(s, req)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPlanLeavesForeignEntries (#834 acceptance): merging into the ACL
// leaves the administrator's entry and every foreign entry — another
// subject, another privilege, several subjects, an AuxiliaryType, a
// device-type target — unchanged in every field of the generated struct.
func TestPlanLeavesForeignEntries(t *testing.T) {
	t.Parallel()
	aux := acldef.AccessControlAuxiliaryTypeEnum(1)
	withAux := entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(2, ptr(level)))
	withAux.AuxiliaryType = &aux
	deviceType := entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, acldef.AccessControlTargetStruct{
		Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x0100)),
	})
	foreign := []acldef.AccessControlEntryStruct{
		administer(),
		entry(acldef.AccessControlEntryPrivilegeView, []uint64{uint64(switchNode)}, target(1, ptr(onOff))),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(otherNode), 0x44}, target(1, ptr(level))),
		withAux,
	}
	limits := link.Limits{SubjectsPerEntry: 4, TargetsPerEntry: 3, EntriesPerFabric: 6}
	entries := slices.Concat(foreign, []acldef.AccessControlEntryStruct{deviceType})
	s := state(nil, entries...)
	setACL(s, lightNode, limits, entries...)
	p := mustPlan(t, s, request(onOff))
	if len(p.ACL) != 1 || len(p.ACL[0].Entries) != len(foreign)+2 {
		t.Fatalf("plan %+v, want the foreign entries and one new", p.ACL)
	}
	got := p.ACL[0].Entries
	for i, want := range entries {
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("entry %d changed:\n got %+v\nwant %+v", i, got[i], want)
		}
	}
	added := got[len(got)-1]
	want := entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(1, ptr(onOff)))
	want.FabricIndex = 0
	if !reflect.DeepEqual(added, want) {
		t.Errorf("new entry %+v, want %+v", added, want)
	}
}

// TestPlanExtendsTheSourcesEntry (#834 acceptance): a second link from
// the source onto the node extends its entry; past TargetsPerEntry a
// further entry of the same shape is added; past EntriesPerFabric the plan
// is refused before any write.
func TestPlanExtendsTheSourcesEntry(t *testing.T) {
	t.Parallel()
	s := state(nil, administer())
	s = applied(t, s, mustPlan(t, s, request(onOff)))
	p := mustPlan(t, s, request(level))
	if es := p.ACL[0].Entries; len(es) != 2 || len(es[1].Targets.Value) != 2 {
		t.Fatalf("second link: %+v, want the source's entry with two targets", es)
	}
	s = applied(t, s, p)

	// Two more: the entry holds three, the fourth opens a second entry.
	p = mustPlan(t, s, request(color, scene))
	es := p.ACL[0].Entries
	if len(es) != 3 || len(es[1].Targets.Value) != 3 || len(es[2].Targets.Value) != 1 {
		t.Fatalf("overflow: %+v, want 3 targets then a further entry", es)
	}
	if len(p.ACL[0].Added) != 2 {
		t.Errorf("added %+v, want two grants", p.ACL[0].Added)
	}

	// Entries full: the administrator, one per other subject, the source's.
	full := state(nil, administer(),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{0x44}, target(1, nil)),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{0x45}, target(1, nil)),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(2, ptr(onOff)), target(2, ptr(level)), target(2, ptr(color))),
	)
	_, err := link.PlanLinks(full, request(onOff))
	var r *link.Refusal
	if !errors.Is(err, link.ErrACLEntriesExhausted) || !errors.As(err, &r) || r.Node != lightNode || r.Needed != 5 || r.Limit != 4 {
		t.Fatalf("full ACL: %v (%+v), want ErrACLEntriesExhausted 5 of 4 on the light", err, r)
	}
}

// TestPlanIsIdempotent: a request that stands plans nothing; a binding
// already present and a grant already covering are kept as they are.
func TestPlanIsIdempotent(t *testing.T) {
	t.Parallel()
	s := state(nil, administer())
	req := link.Request{Source: source, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff, onOff, level}}}}
	p := mustPlan(t, s, req)
	if p.Removal() || len(p.AddedBindings) != 2 || len(p.ACL) != 1 || len(p.ACL[0].Added) != 2 {
		t.Fatalf("first plan %+v, want two bindings and two grants", p)
	}
	if again := mustPlan(t, applied(t, s, p), req); !again.Empty() {
		t.Fatalf("second plan %+v, want empty", again)
	}
}

// TestPlanRemovalRestores (#834 acceptance): creating links and removing
// them restores both lists exactly; a grant another binding of the source
// node still needs stays; removing a link that does not stand plans
// nothing.
func TestPlanRemovalRestores(t *testing.T) {
	t.Parallel()
	existing := []bindingdef.TargetStruct{{Group: ptr(datatype.GroupID(7)), FabricIndex: 1}}
	before := state(existing, administer(), entry(acldef.AccessControlEntryPrivilegeView, nil))
	s := applied(t, before, mustPlan(t, before, link.Request{Source: source, Targets: []link.Target{
		{Endpoint: light, Clusters: []datatype.ClusterID{onOff, level, color, scene}},
	}}))
	for _, c := range []datatype.ClusterID{scene, onOff, color, level} {
		p, err := link.PlanRemoval(s, one(link.Link{Source: source, Target: light, Cluster: &c}))
		if err != nil {
			t.Fatal(err)
		}
		if !p.Removal() || len(p.RemovedBindings) != 1 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 {
			t.Fatalf("removal of 0x%04X: %+v", c, p)
		}
		s = applied(t, s, p)
	}
	if !reflect.DeepEqual(bindingsOf(s), bindingsOf(before)) {
		t.Errorf("bindings %+v, want %+v", bindingsOf(s), bindingsOf(before))
	}
	if !reflect.DeepEqual(entriesOf(s, lightNode), entriesOf(before, lightNode)) {
		t.Errorf("ACL %+v, want %+v", entriesOf(s, lightNode), entriesOf(before, lightNode))
	}
	if p, err := link.PlanRemoval(s, one(link.Link{Source: source, Target: light, Cluster: ptr(onOff)})); err != nil || !p.Empty() {
		t.Errorf("removal of a link that does not stand: %+v %v, want empty", p, err)
	}

	// A grant whose binding is gone (an Orphan) is dropped by the link's
	// removal all the same.
	orphan := state(nil, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(1, ptr(onOff))))
	if f := link.Evaluate(orphan); len(f) != 1 || f[0].Kind != link.Orphan {
		t.Fatalf("findings %+v, want the orphan", f)
	}
	if p, err := link.PlanRemoval(orphan, one(link.Link{Source: source, Target: light, Cluster: ptr(onOff)})); err != nil || len(p.RemovedBindings) != 0 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 {
		t.Errorf("removal of an orphan's link: %+v %v, want the grant dropped", p, err)
	}

	// Another endpoint of the source binds the same pair: the grant stays.
	two := state(nil, administer())
	two = applied(t, two, mustPlan(t, two, request(onOff)))
	second := link.Endpoint{Node: switchNode, Endpoint: 2}
	setBindings(two, second, nil)
	p := mustPlan(t, two, link.Request{Source: second, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}}}})
	if len(p.AddedBindings) != 1 || len(p.ACL) != 0 {
		t.Fatalf("the second endpoint's link: %+v, want a binding and no grant", p)
	}
	two = applied(t, two, p)
	p, err := link.PlanRemoval(two, one(link.Link{Source: source, Target: light, Cluster: ptr(onOff)}))
	if err != nil || len(p.RemovedBindings) != 1 || len(p.ACL) != 0 {
		t.Fatalf("removal with the pair still bound: %+v %v, want the binding only", p, err)
	}

	// An endpoint-wide grant covers an OnOff link added after it; removing
	// the endpoint-wide link keeps its target while the OnOff link needs it.
	wide := state(nil, administer())
	wide = applied(t, wide, mustPlan(t, wide, link.Request{Source: source, Targets: []link.Target{{Endpoint: light, AllClusters: true}}}))
	p = mustPlan(t, wide, request(onOff))
	if len(p.AddedBindings) != 1 || len(p.ACL) != 0 {
		t.Fatalf("OnOff under an endpoint-wide grant: %+v, want the binding only", p)
	}
	wide = applied(t, wide, p)
	p, err = link.PlanRemoval(wide, one(link.Link{Source: source, Target: light}))
	if err != nil || len(p.RemovedBindings) != 1 || len(p.ACL) != 0 {
		t.Fatalf("removal of the endpoint-wide link: %+v %v, want its binding only", p, err)
	}
}

// TestDropBesideAnUncoveredPair: a pair still bound but already uncovered
// before a drop blocks nothing — the removal drops its grant and Evaluate
// names an unneeded grant an orphan; a drop that would uncover a pair
// covered before stays refused, however many others are uncovered.
func TestDropBesideAnUncoveredPair(t *testing.T) {
	t.Parallel()
	subject := []uint64{uint64(switchNode)}
	onOffLink := bindingdef.TargetStruct{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(1)), Cluster: ptr(onOff)}
	levelLink := bindingdef.TargetStruct{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(1)), Cluster: ptr(level)}

	// Level is bound and Missing; removing the OnOff link drops its grant.
	s := state([]bindingdef.TargetStruct{onOffLink, levelLink}, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, ptr(onOff))))
	p, err := link.PlanRemoval(s, one(link.Link{Source: source, Target: light, Cluster: ptr(onOff)}))
	if err != nil || len(p.RemovedBindings) != 1 || len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 {
		t.Fatalf("removal beside a Missing pair: %+v %v, want the binding and the grant dropped", p, err)
	}
	if got := entriesOf(applied(t, s, p), lightNode); !reflect.DeepEqual(got, []acldef.AccessControlEntryStruct{administer()}) {
		t.Errorf("ACL after the removal %+v, want the administrator's entry alone", got)
	}

	// The same grant with only the Missing Level binding is an orphan.
	orphan := state([]bindingdef.TargetStruct{levelLink}, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, ptr(onOff))))
	f := link.Evaluate(orphan)
	kinds := make([]link.FindingKind, 0, len(f))
	for _, x := range f {
		kinds = append(kinds, x.Kind)
	}
	if want := []link.FindingKind{link.Missing, link.Orphan}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("findings %v, want %v", kinds, want)
	}

	// Least privilege the other way: an endpoint-wide grant an OnOff link on
	// endpoint 1 rests on stays when the endpoint-wide link is removed, even
	// beside a Missing pair on endpoint 2.
	ep2 := bindingdef.TargetStruct{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(2)), Cluster: ptr(onOff)}
	wideLink := bindingdef.TargetStruct{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(1))}
	wide := state([]bindingdef.TargetStruct{wideLink, onOffLink, ep2}, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, nil)))
	p, err = link.PlanRemoval(wide, one(link.Link{Source: source, Target: light}))
	if err != nil || len(p.RemovedBindings) != 1 || len(p.ACL) != 0 {
		t.Fatalf("removal of the endpoint-wide link beside a Missing pair: %+v %v, want its binding only", p, err)
	}
	if f := link.Evaluate(wide); slices.ContainsFunc(f, func(x link.Finding) bool { return x.Kind == link.Orphan }) {
		t.Errorf("findings %+v, want no orphan: the OnOff link rests on the endpoint-wide grant", f)
	}
}

// TestCovering (#834 acceptance): View and ProxyView do not cover; Operate,
// Manage and Administer do; wildcard subjects and targets do; an entry
// naming several subjects does; an endpoint-wide link is covered only by
// an endpoint-wide or wider grant.
func TestCovering(t *testing.T) {
	t.Parallel()
	subject := []uint64{uint64(switchNode)}
	cases := []struct {
		name    string
		entry   acldef.AccessControlEntryStruct
		all     bool
		covered bool
	}{
		{"View", entry(acldef.AccessControlEntryPrivilegeView, subject, target(1, ptr(onOff))), false, false},
		{"ProxyView", entry(acldef.AccessControlEntryPrivilegeProxyView, subject, target(1, ptr(onOff))), false, false},
		{"Operate", entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, ptr(onOff))), false, true},
		{"Manage", entry(acldef.AccessControlEntryPrivilegeManage, subject, target(1, ptr(onOff))), false, true},
		{"Administer", entry(acldef.AccessControlEntryPrivilegeAdminister, subject, target(1, ptr(onOff))), false, true},
		{"wildcard subjects", entry(acldef.AccessControlEntryPrivilegeOperate, nil, target(1, ptr(onOff))), false, true},
		{"empty subjects", entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{}, target(1, ptr(onOff))), false, true},
		{"wildcard targets", entry(acldef.AccessControlEntryPrivilegeOperate, subject), false, true},
		{"endpoint-wide target", entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, nil)), false, true},
		{"several subjects", entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{0x44, uint64(switchNode)}, target(1, ptr(onOff))), false, true},
		{"another subject", entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{0x44}, target(1, ptr(onOff))), false, false},
		{"another endpoint", entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(2, ptr(onOff))), false, false},
		{"a CAT subject", entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{0xFFFF_FFFD_0001_0001}, target(1, ptr(onOff))), false, false},
		{"all clusters by a cluster grant", entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, ptr(onOff))), true, false},
		{"all clusters by an endpoint-wide grant", entry(acldef.AccessControlEntryPrivilegeOperate, subject, target(1, nil)), true, true},
		{"all clusters by wildcard targets", entry(acldef.AccessControlEntryPrivilegeManage, subject), true, true},
		{"all clusters by View", entry(acldef.AccessControlEntryPrivilegeView, subject), true, false},
	}
	for _, tc := range cases {
		b := bindingdef.TargetStruct{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(1))}
		if !tc.all {
			b.Cluster = ptr(onOff)
		}
		s := state([]bindingdef.TargetStruct{b}, administer(), tc.entry)
		f := link.Evaluate(s)
		want := link.Missing
		if tc.covered {
			want = link.Covered
		}
		if len(f) == 0 || f[0].Kind != want {
			t.Errorf("%s: %+v, want %v", tc.name, f, want)
		}
		req := request(onOff)
		if tc.all {
			req = link.Request{Source: source, Targets: []link.Target{{Endpoint: light, AllClusters: true}}}
		}
		setBindings(s, source, nil)
		p := mustPlan(t, s, req)
		if (len(p.ACL) == 0) != tc.covered {
			t.Errorf("%s: plan %+v, covered %v", tc.name, p.ACL, tc.covered)
		}
	}
}

// TestEvaluateFindings: a group binding is skipped, a target the state
// did not read is unread, a grant of the operation's shape no binding
// needs is an orphan — and a grant of another shape never is.
func TestEvaluateFindings(t *testing.T) {
	t.Parallel()
	bindings := []bindingdef.TargetStruct{
		{Group: ptr(datatype.GroupID(7))},
		{Node: ptr(otherNode), Endpoint: ptr(datatype.EndpointNumber(1)), Cluster: ptr(onOff)},
		{Node: ptr(lightNode), Endpoint: ptr(datatype.EndpointNumber(1)), Cluster: ptr(onOff)},
	}
	s := state(bindings, administer(),
		entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(1, ptr(onOff)), target(1, ptr(level))),
		entry(acldef.AccessControlEntryPrivilegeManage, []uint64{uint64(switchNode)}, target(3, ptr(onOff))),
	)
	f := link.Evaluate(s)
	kinds := make([]link.FindingKind, 0, len(f))
	for _, x := range f {
		kinds = append(kinds, x.Kind)
	}
	want := []link.FindingKind{link.Skipped, link.Unread, link.Covered, link.Orphan}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("findings %v, want %v", kinds, want)
	}
	if g := f[3].Grant; g.Subject != switchNode || g.Target != light || g.Cluster == nil || *g.Cluster != level {
		t.Errorf("orphan %+v, want the Level grant", g)
	}

	// An endpoint-wide target a cluster binding rests on is no orphan: its
	// drop would leave the binding uncovered.
	wide := state(bindings[2:], administer(), entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(1, nil)))
	if f := link.Evaluate(wide); len(f) != 1 || f[0].Kind != link.Covered {
		t.Errorf("endpoint-wide grant under a cluster binding: %+v, want Covered and no Orphan", f)
	}
}

// TestPlanRefusals: every refusal comes before any write, typed.
func TestPlanRefusals(t *testing.T) {
	t.Parallel()
	s := state(nil, administer())
	s.Nodes[goneNode] = link.NodeState{Unknown: true}
	cases := []struct {
		name string
		req  link.Request
		want error
	}{
		{"no clusters", link.Request{Source: source, Targets: []link.Target{{Endpoint: light}}}, link.ErrNoClusters},
		{"both", link.Request{Source: source, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}, AllClusters: true}}}, link.ErrConflictingClusters},
		{"a node not read", link.Request{Source: source, Targets: []link.Target{{Endpoint: link.Endpoint{Node: otherNode, Endpoint: 1}, Clusters: []datatype.ClusterID{onOff}}}}, link.ErrNotRead},
		{"an unknown node", link.Request{Source: source, Targets: []link.Target{{Endpoint: link.Endpoint{Node: goneNode, Endpoint: 1}, Clusters: []datatype.ClusterID{onOff}}}}, link.ErrUnknownNode},
		{"an unknown source", link.Request{Source: link.Endpoint{Node: goneNode, Endpoint: 1}, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}}}}, link.ErrUnknownNode},
		{"a source not read", link.Request{Source: light, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}}}}, link.ErrNotRead},
		{"no Binding list", link.Request{Source: link.Endpoint{Node: switchNode, Endpoint: 9}, Targets: []link.Target{{Endpoint: light, Clusters: []datatype.ClusterID{onOff}}}}, client.ErrNoList},
	}
	for _, tc := range cases {
		if _, err := link.PlanLinks(s, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	unknown := state(nil, administer())
	setACL(unknown, lightNode, link.Limits{}, entriesOf(unknown, lightNode)...)
	if _, err := link.PlanLinks(unknown, request(onOff)); !errors.Is(err, link.ErrLimitsUnknown) {
		t.Errorf("unknown limits: %v, want ErrLimitsUnknown", err)
	}
	// A link that is covered needs no write and no limits.
	setACL(unknown, lightNode, link.Limits{}, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}))
	if p, err := link.PlanLinks(unknown, request(onOff)); err != nil || len(p.ACL) != 0 {
		t.Errorf("covered under unknown limits: %+v %v, want the binding only", p, err)
	}
	if _, err := link.PlanRemoval(s, one(link.Link{Source: source, Target: link.Endpoint{Node: otherNode, Endpoint: 1}})); !errors.Is(err, link.ErrNotRead) {
		t.Errorf("removal on a node not read: %v", err)
	}
}

// TestPlanSameNode (#834): a target on the source's own node is a binding
// and no grant — the state carries no ACL for the node — the binding
// evaluates Local, never Orphan, and its removal drops the binding only.
func TestPlanSameNode(t *testing.T) {
	t.Parallel()
	own := link.Endpoint{Node: switchNode, Endpoint: 2}
	s := state(nil, administer())
	p, err := link.PlanLinks(s, link.Request{Source: source, Targets: []link.Target{
		{Endpoint: own, Clusters: []datatype.ClusterID{onOff}},
		{Endpoint: light, Clusters: []datatype.ClusterID{onOff}},
	}})
	if err != nil || len(p.AddedBindings) != 2 || len(p.ACL) != 1 || p.ACL[0].Node != lightNode {
		t.Fatalf("same-node and light: %+v %v, want two bindings and the light's grant only", p, err)
	}
	s = applied(t, s, p)
	// An entry of the operation's shape naming the source on its own node
	// (the earlier CLI wrote one) is neither judged nor dropped.
	setACL(s, switchNode, minima, administer(), entry(acldef.AccessControlEntryPrivilegeOperate, []uint64{uint64(switchNode)}, target(3, ptr(level))))
	f := link.Evaluate(s)
	if len(f) != 2 || f[0].Kind != link.Local || f[0].Link.Target != own || f[1].Kind != link.Covered {
		t.Fatalf("findings %+v, want Local then Covered", f)
	}
	own1 := s.Nodes[switchNode]
	own1.ACL = nil
	s.Nodes[switchNode] = own1
	r, err := link.PlanRemoval(s, one(link.Link{Source: source, Target: own, Cluster: ptr(onOff)}))
	if err != nil || !r.Removal() || len(r.RemovedBindings) != 1 || len(r.ACL) != 0 {
		t.Fatalf("same-node removal: %+v %v, want the binding only", r, err)
	}
}

// TestNames: every kind, stage and outcome has its name, and the errors
// name what they concern.
func TestNames(t *testing.T) {
	t.Parallel()
	var names []string
	for k := link.Covered; k <= link.SubjectUnread; k++ {
		names = append(names, k.String())
	}
	for k := link.StepAwaitWake; k <= link.StepQueued; k++ {
		names = append(names, "step "+k.String())
	}
	for o := link.BindingUnchanged; o <= link.BindingUnknown; o++ {
		names = append(names, "binding "+o.String())
	}
	names = append(names, "stage "+link.StageACL.String(), "stage "+link.StageBinding.String(), "stage "+link.StageCheck.String())
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || seen[n] {
			t.Errorf("a value without a name of its own among %v", names)
		}
		seen[n] = true
	}
	if link.FindingKind(0).String() != "unknown" || link.StepKind(0).String() != "unknown" || link.Stage(0).String() != "unknown" || link.BindingOutcome(0).String() != "unset" {
		t.Error("the zero values are named")
	}
	r := &link.Refusal{Node: lightNode, Needed: 5, Limit: 4, Err: link.ErrACLEntriesExhausted}
	if msg := r.Error(); msg != "link: the target's access-control entries are exhausted: node 0x0000000000000022 needs 5, allows 4" {
		t.Errorf("refusal %q", msg)
	}
	if msg := (&link.Refusal{Node: lightNode, Err: link.ErrUnknownNode}).Error(); msg != "link: unknown node: node 0x0000000000000022" {
		t.Errorf("refusal %q", msg)
	}
	ae := &link.ApplyError{Stage: link.StageBinding, Node: switchNode, Err: link.ErrBindingTableFull, Binding: link.BindingPartial, Grants: []link.GrantOutcome{{Stands: true}, {}}}
	if msg := ae.Error(); msg != "link: Binding write on node 0x0000000000000011: link: the source's binding table is full; binding partial; 1 grant(s) stand" {
		t.Errorf("apply error %q", msg)
	}
}
