// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// linkSite is a fabrictest site with two device nodes on one controller:
// a switch (an OnOffLightSwitch, the Binding's source) and a light; with
// newLinkSite2 a second light.
type linkSite struct {
	site          *fabrictest.Site
	ctx           context.Context
	op            *link.Operator
	nodes         map[datatype.NodeID]*client.Node
	sw, lt, lt2   *client.Node
	swID, ltID    datatype.NodeID
	lt2ID         datatype.NodeID
	swEP, ltEP    datatype.EndpointNumber
	sw2EP         datatype.EndpointNumber // the switch node's second switch
	lt2EP         datatype.EndpointNumber
	source, light link.Endpoint
	light2        link.Endpoint
	sw3           link.Endpoint // a switch on the second light's node
}

func newLinkSite(t *testing.T) *linkSite {
	t.Helper()
	return newLinkSiteOf(t, false)
}

func newLinkSite2(t *testing.T) *linkSite {
	t.Helper()
	return newLinkSiteOf(t, true)
}

func newLinkSiteOf(t *testing.T, second bool) *linkSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	sw, err := device.NewOnOffLightSwitch(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("switch"), Name: "switch"})
	if err != nil {
		t.Fatal(err)
	}
	sw2, err := device.NewOnOffLightSwitch(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("switch2"), Name: "switch2"})
	if err != nil {
		t.Fatal(err)
	}
	lt, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	swDev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{sw, sw2}})
	// A discriminator of its own, so the light's discovery does not find
	// the switch.
	ltDev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{lt}, Configure: func(cfg *node.Config) { cfg.Commissioning.Discriminator = fabrictest.DefaultDiscriminator + 1 }})
	ctl := site.AddController(fabrictest.ControllerOptions{})
	s := &linkSite{site: site, ctx: ctx}
	if s.sw, err = ctl.CommissionNode(ctx, swDev, client.CommissionOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}}); err != nil {
		t.Fatal(err)
	}
	if s.lt, err = ctl.CommissionNode(ctx, ltDev, client.CommissionOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}}); err != nil {
		t.Fatal(err)
	}
	swAddr, _ := s.sw.PeerAddress()
	ltAddr, _ := s.lt.PeerAddress()
	s.swID, s.ltID = swAddr.NodeID, ltAddr.NodeID
	s.swEP, _ = sw.EndpointNumber()
	s.sw2EP, _ = sw2.EndpointNumber()
	s.ltEP, _ = lt.EndpointNumber()
	s.source = link.Endpoint{Node: s.swID, Endpoint: s.swEP}
	s.light = link.Endpoint{Node: s.ltID, Endpoint: s.ltEP}
	s.nodes = map[datatype.NodeID]*client.Node{s.swID: s.sw, s.ltID: s.lt}
	if second {
		lt2, err := device.NewOnOffLight(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("light2"), Name: "light2"})
		if err != nil {
			t.Fatal(err)
		}
		sw3, err := device.NewOnOffLightSwitch(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("switch3"), Name: "switch3"})
		if err != nil {
			t.Fatal(err)
		}
		lt2Dev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{lt2, sw3}, Configure: func(cfg *node.Config) { cfg.Commissioning.Discriminator = fabrictest.DefaultDiscriminator + 2 }})
		if s.lt2, err = ctl.CommissionNode(ctx, lt2Dev, client.CommissionOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}}); err != nil {
			t.Fatal(err)
		}
		addr, _ := s.lt2.PeerAddress()
		s.lt2ID = addr.NodeID
		s.lt2EP, _ = lt2.EndpointNumber()
		s.light2 = link.Endpoint{Node: s.lt2ID, Endpoint: s.lt2EP}
		ep3, _ := sw3.EndpointNumber()
		s.sw3 = link.Endpoint{Node: s.lt2ID, Endpoint: ep3}
		s.nodes[s.lt2ID] = s.lt2
	}
	s.op = s.operator(link.Config{})
	return s
}

// operator is an Operator over the site's nodes with cfg's other fields.
func (s *linkSite) operator(cfg link.Config) *link.Operator {
	cfg.Nodes = func(id datatype.NodeID) (*client.Node, bool) { n, ok := s.nodes[id]; return n, ok }
	cfg.List = func() []datatype.NodeID { return slices.Sorted(maps.Keys(s.nodes)) }
	return link.New(cfg)
}

func (s *linkSite) read(t *testing.T) link.State {
	t.Helper()
	st, err := s.op.Read(s.ctx, s.request(onOff).Query(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (s *linkSite) request(clusters ...datatype.ClusterID) link.Request {
	return link.Request{Source: s.source, Targets: []link.Target{{Endpoint: s.light, Clusters: clusters}}}
}

func (s *linkSite) plan(t *testing.T, req link.Request) link.Plan {
	t.Helper()
	p, err := link.PlanLinks(s.read(t), req)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// setBindings writes the switch's Binding list as the test needs it.
func (s *linkSite) setBindings(t *testing.T, list []bindingdef.TargetStruct) {
	t.Helper()
	s.setBindingsOn(t, s.swEP, list)
}

func (s *linkSite) setBindingsOn(t *testing.T, ep datatype.EndpointNumber, list []bindingdef.TargetStruct) {
	t.Helper()
	path := client.AttributeAt(ep, bindingdef.ClusterID, bindingdef.AttrBinding)
	if err := client.UpdateFabricScopedList(s.ctx, s.sw, path, func([]bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) { return list, nil }); err != nil {
		t.Fatal(err)
	}
}

// addForeign appends an entry of another subject to the light's ACL.
func (s *linkSite) addForeign(subject uint64) error {
	return client.UpdateFabricScopedList(s.ctx, s.lt, client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return append(es, acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeView, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{subject}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](),
		}), nil
	})
}

type steps struct {
	mu  sync.Mutex
	got []link.Step
}

func (r *steps) record(s link.Step) {
	r.mu.Lock()
	r.got = append(r.got, s)
	r.mu.Unlock()
}

func (r *steps) kinds() []link.StepKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]link.StepKind, 0, len(r.got))
	for _, s := range r.got {
		out = append(out, s.Kind)
	}
	return out
}

// TestApplyWritesACLBeforeBinding (#834 acceptance): the grant goes on the
// light before the Binding on the switch; the link then evaluates as
// covered, applying it again plans nothing, and Remove restores both
// lists as they were.
func TestApplyWritesACLBeforeBinding(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	before := s.read(t)
	if l := before.Nodes[s.ltID].ACL.Limits; l.SubjectsPerEntry == 0 || l.TargetsPerEntry == 0 || l.EntriesPerFabric == 0 {
		t.Fatalf("limits %+v, want the light's reported limits", l)
	}
	var mu sync.Mutex
	var order []link.Stage
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		mu.Lock()
		order = append(order, st)
		mu.Unlock()
	})
	rec := &steps{}
	res, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff)), rec.record)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []link.Stage{link.StageACL, link.StageBinding}) {
		t.Errorf("write order %v, want ACL then Binding", order)
	}
	if want := []link.StepKind{link.StepWriteACL, link.StepWriteBinding}; !reflect.DeepEqual(rec.kinds(), want) {
		t.Errorf("steps %v, want %v", rec.kinds(), want)
	}
	if !res.Binding || !reflect.DeepEqual(res.ACL, []datatype.NodeID{s.ltID}) || res.Retries != 0 {
		t.Errorf("result %+v", res)
	}
	after := s.read(t)
	if f := link.Evaluate(after); len(f) != 1 || f[0].Kind != link.Covered {
		t.Fatalf("findings %+v, want the link covered", f)
	}
	if p := s.plan(t, s.request(onOff)); !p.Empty() {
		t.Errorf("the second plan %+v, want empty", p)
	}
	if _, err := s.op.Remove(s.ctx, one(link.Link{Source: s.source, Target: s.light, Cluster: new(onOff)}), nil); err != nil {
		t.Fatal(err)
	}
	restored := s.read(t)
	if !reflect.DeepEqual(restored.Nodes[s.swID].Bindings[s.swEP], before.Nodes[s.swID].Bindings[s.swEP]) || !reflect.DeepEqual(restored.Nodes[s.ltID].ACL.Entries, before.Nodes[s.ltID].ACL.Entries) {
		t.Errorf("after Remove:\n%+v\nwant\n%+v", restored, before)
	}
}

// TestApplyRestoresAfterABindingFailure (#834 acceptance): a Binding
// write the switch refuses after the grant was written — its table full
// at the second new entry — leaves the switch's list restored, the grant
// withdrawn, and the error names both; with the table full at the first
// new entry the re-read finds the list unchanged.
func TestApplyRestoresAfterABindingFailure(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	other := datatype.NodeID(0x77)
	fill := func(n int) []bindingdef.TargetStruct {
		out := make([]bindingdef.TargetStruct, 0, n)
		for i := range n {
			ep := datatype.EndpointNumber(i + 1)
			out = append(out, bindingdef.TargetStruct{Node: &other, Endpoint: &ep})
		}
		return out
	}
	for _, tc := range []struct {
		held int
		want link.BindingOutcome
	}{{15, link.BindingRestored}, {16, link.BindingUnchanged}} {
		s.setBindings(t, fill(tc.held))
		before := s.read(t)
		rec := &steps{}
		_, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff, level)), rec.record)
		ae, ok := errors.AsType[*link.ApplyError](err)
		if !ok || !errors.Is(err, link.ErrBindingTableFull) || ae.Stage != link.StageBinding || ae.Node != s.swID || ae.Binding != tc.want {
			t.Fatalf("held %d: %v (%+v), want a Binding failure, %v", tc.held, err, ae, tc.want)
		}
		if se, ok := errors.AsType[*client.StatusError](err); !ok || se.Status != contract.StatusResourceExhausted {
			t.Errorf("held %d: the device's status is not reachable: %v", tc.held, err)
		}
		if len(ae.Grants) != 2 || ae.Grants[0].Stands || ae.Grants[1].Stands {
			t.Errorf("held %d: grants %+v, want both withdrawn", tc.held, ae.Grants)
		}
		if !slices.Contains(rec.kinds(), link.StepRestoreBinding) || !slices.Contains(rec.kinds(), link.StepWithdraw) {
			t.Errorf("held %d: steps %v", tc.held, rec.kinds())
		}
		after := s.read(t)
		if !reflect.DeepEqual(after.Nodes[s.swID].Bindings[s.swEP], before.Nodes[s.swID].Bindings[s.swEP]) {
			t.Errorf("held %d: switch Binding %d entries, want the %d before", tc.held, len(after.Nodes[s.swID].Bindings[s.swEP]), len(before.Nodes[s.swID].Bindings[s.swEP]))
		}
		if !reflect.DeepEqual(after.Nodes[s.ltID].ACL.Entries, before.Nodes[s.ltID].ACL.Entries) {
			t.Errorf("held %d: light ACL %+v, want %+v", tc.held, after.Nodes[s.ltID].ACL.Entries, before.Nodes[s.ltID].ACL.Entries)
		}
	}
}

// TestApplyReplansOnceOnDataVersionMismatch (#834 acceptance): a change
// to the light's ACL between the apply's read and write makes the write
// DATA_VERSION_MISMATCH; the apply recomputes on a fresh read and writes
// once more, keeping the other client's entry. A change before every
// write fails the second time, and nothing of the plan stands.
func TestApplyReplansOnceOnDataVersionMismatch(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	if err := s.addForeign(0x9000); err != nil {
		t.Fatal(err)
	}
	// The other client renames its entry's subject: a change of the list
	// that leaves the plan's diff as it is.
	var mu sync.Mutex
	n := 0
	interleave := func(times int) {
		mu.Lock()
		n = 0
		mu.Unlock()
		link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
			mu.Lock()
			defer mu.Unlock()
			if st != link.StageACL || n >= times {
				return
			}
			n++
			err := client.UpdateFabricScopedList(s.ctx, s.lt, client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
				for i := range es {
					if es[i].Privilege == acldef.AccessControlEntryPrivilegeView {
						es[i].Subjects = spec.ValueOf([]uint64{es[i].Subjects.Value[0] + 1})
					}
				}
				return es, nil
			})
			if err != nil {
				t.Errorf("the interleaved write: %v", err)
			}
		})
	}
	interleave(1)
	rec := &steps{}
	res, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff)), rec.record)
	if err != nil {
		t.Fatal(err)
	}
	if res.Retries != 1 || !slices.Contains(rec.kinds(), link.StepRetry) {
		t.Errorf("result %+v, steps %v, want one retry", res, rec.kinds())
	}
	acl := s.read(t).Nodes[s.ltID].ACL.Entries
	if len(acl) != 3 || !slices.ContainsFunc(acl, func(e acldef.AccessControlEntryStruct) bool { return e.Subjects.Value[0] == 0x9001 }) {
		t.Fatalf("light ACL %+v, want the administrator's, the other client's and the grant", acl)
	}

	// Every write interleaved: the second mismatch is the error.
	interleave(2)
	before := s.read(t)
	_, err = s.op.Apply(s.ctx, s.plan(t, s.request(level)), nil)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if se, isStatus := errors.AsType[*client.StatusError](err); !ok || !isStatus || se.Status != contract.StatusDataVersionMismatch || ae.Stage != link.StageACL || ae.Binding != link.BindingUnchanged {
		t.Fatalf("two mismatches: %v, want DATA_VERSION_MISMATCH at the ACL", err)
	}
	if len(ae.Grants) != 0 {
		t.Errorf("grants %+v, want none: the refused write wrote nothing", ae.Grants)
	}
	after := s.read(t)
	if len(after.Nodes[s.ltID].ACL.Entries) != len(before.Nodes[s.ltID].ACL.Entries) || !reflect.DeepEqual(after.Nodes[s.swID].Bindings[s.swEP], before.Nodes[s.swID].Bindings[s.swEP]) {
		t.Errorf("after the failure %+v, want the interleaved changes only", after)
	}
}

// TestApplyRefusesAStalePlan: a plan whose diff no longer holds on the
// fresh read — the grant was written in between — is ErrStalePlan, and
// nothing is written.
func TestApplyRefusesAStalePlan(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	stale := s.plan(t, s.request(onOff))
	if _, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff)), nil); err != nil {
		t.Fatal(err)
	}
	before := s.read(t)
	_, err := s.op.Apply(s.ctx, stale, nil)
	if ae, ok := errors.AsType[*link.ApplyError](err); !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageACL {
		t.Fatalf("stale plan: %v, want ErrStalePlan at the ACL", err)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("the stale plan wrote:\n%+v\nwant\n%+v", after, before)
	}

	// A removal of a grant that went in between is refused before the first
	// write: the Binding stays.
	dropGrant := func() {
		t.Helper()
		if err := client.UpdateFabricScopedList(s.ctx, s.lt, client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
			return es[:1], nil // the administrator's entry only
		}); err != nil {
			t.Error(err)
		}
	}
	remove := one(link.Link{Source: s.source, Target: s.light, Cluster: new(onOff)})
	removal, err := link.PlanRemoval(s.read(t), remove)
	if err != nil {
		t.Fatal(err)
	}
	dropGrant()
	before = s.read(t)
	_, err = s.op.Apply(s.ctx, removal, nil)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageCheck || ae.Node != s.ltID || ae.Binding != link.BindingUnchanged {
		t.Fatalf("stale removal: %v (%+v), want ErrStalePlan before the first write", err, ae)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("the stale removal wrote:\n%+v\nwant\n%+v", after, before)
	}

	// The same change after that look, before the ACL write: the Binding is
	// removed, and the error names the grant as it was planned.
	if _, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff)), nil); err != nil {
		t.Fatal(err)
	}
	if removal, err = link.PlanRemoval(s.read(t), remove); err != nil {
		t.Fatal(err)
	}
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		if st == link.StageBinding {
			dropGrant()
		}
	})
	_, err = s.op.Apply(s.ctx, removal, nil)
	ae, ok = errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageACL || ae.Binding != link.BindingWritten || len(ae.Grants) != 1 || !ae.Grants[0].Stands {
		t.Fatalf("removal overtaken: %v (%+v), want ErrStalePlan at the ACL with the Binding written", err, ae)
	}
	if got := s.read(t).Nodes[s.swID].Bindings[s.swEP]; len(got) != 0 {
		t.Errorf("switch Binding %+v, want the binding removed", got)
	}
}

// TestApplyAwaitsASleepingSource: a write to a source that sleeps reports
// StepAwaitWake first; a cancel during the wait ends the apply with the
// context's error, the Binding unchanged and the grant withdrawn.
func TestApplyAwaitsASleepingSource(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	expected := time.Now().Add(time.Hour)
	link.SetDelivery(s.op, func(id datatype.NodeID) client.Delivery {
		if id == s.swID {
			return client.Delivery{Kind: client.DeliverHeld, CheckIn: expected, Limit: time.Minute}
		}
		return client.Delivery{Kind: client.DeliverNow, Limit: time.Second}
	})
	before := s.read(t)
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	rec := &steps{}
	_, err := s.op.Apply(ctx, s.plan(t, s.request(onOff)), func(st link.Step) {
		rec.record(st)
		if st.Kind == link.StepAwaitWake && st.Node == s.swID {
			cancel()
		}
	})
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, context.Canceled) || ae.Stage != link.StageBinding || ae.Binding != link.BindingUnchanged {
		t.Fatalf("cancelled wait: %v, want context.Canceled at the Binding, unchanged", err)
	}
	if len(ae.Grants) != 1 || ae.Grants[0].Stands {
		t.Errorf("grants %+v, want the grant withdrawn", ae.Grants)
	}
	if k := rec.kinds(); len(k) < 3 || k[0] != link.StepWriteACL || k[1] != link.StepAwaitWake {
		t.Errorf("steps %v, want the ACL write, then the wait", k)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the cancel:\n%+v\nwant\n%+v", after, before)
	}
}

// TestPlanRefusesAFullACL (#834 acceptance): a light whose fabric already
// holds AccessControlEntriesPerFabric entries refuses the plan before any
// write.
func TestPlanRefusesAFullACL(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	limit := int(s.read(t).Nodes[s.ltID].ACL.Limits.EntriesPerFabric)
	for i := 1; i < limit; i++ {
		if err := s.addForeign(0x9000 + uint64(i)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := link.PlanLinks(s.read(t), s.request(onOff))
	if r, ok := errors.AsType[*link.Refusal](err); !ok || !errors.Is(err, link.ErrACLEntriesExhausted) || r.Needed != limit+1 || r.Limit != limit {
		t.Fatalf("full ACL: %v, want ErrACLEntriesExhausted", err)
	}
	req := s.request(onOff)
	req.Source.Node = 0x99
	st, err := s.op.Read(s.ctx, req.Query(), nil)
	if err != nil || !st.Nodes[0x99].Unknown {
		t.Fatalf("a source the controller does not hold: %+v %v, want it unknown", st.Nodes[0x99], err)
	}
	if _, err := link.PlanLinks(st, req); !errors.Is(err, link.ErrUnknownNode) {
		t.Errorf("unknown source: %v, want ErrUnknownNode", err)
	}
}

// TestApplyRestoreRetriesOnce: a change to the switch's list between the
// restore's read and write makes it DATA_VERSION_MISMATCH; the restore
// reads again and writes the earlier list back. A change before both
// attempts leaves the list neither — BindingPartial — and a rollback that
// cannot read the list at all is BindingUnknown, its grant standing.
func TestApplyRestoreRetriesOnce(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	other := datatype.NodeID(0x77)
	fill := func(n int) []bindingdef.TargetStruct {
		out := make([]bindingdef.TargetStruct, 0, n)
		for i := range n {
			ep := datatype.EndpointNumber(i + 1)
			out = append(out, bindingdef.TargetStruct{Node: &other, Endpoint: &ep})
		}
		return out
	}
	var mu sync.Mutex
	interleaved := 0
	interleave := func(times int) {
		mu.Lock()
		interleaved = 0
		mu.Unlock()
		link.SetBeforeRestore(s.op, func(datatype.NodeID) {
			mu.Lock()
			defer mu.Unlock()
			if interleaved >= times {
				return
			}
			interleaved++
			s.setBindings(t, fill(3))
		})
	}
	for _, tc := range []struct {
		times int
		want  link.BindingOutcome
	}{{1, link.BindingRestored}, {2, link.BindingPartial}} {
		s.setBindings(t, fill(15))
		before := s.read(t)
		interleave(tc.times)
		rec := &steps{}
		_, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff, level)), rec.record)
		ae, ok := errors.AsType[*link.ApplyError](err)
		if !ok || ae.Stage != link.StageBinding || ae.Binding != tc.want {
			t.Fatalf("interleaved %d: %v (%+v), want the Binding %v", tc.times, err, ae, tc.want)
		}
		if n := slices.Index(rec.kinds(), link.StepRestoreBinding); n < 0 || rec.kinds()[n+1] != link.StepRestoreBinding {
			t.Errorf("interleaved %d: steps %v, want the restore twice", tc.times, rec.kinds())
		}
		if len(ae.Grants) != 2 || ae.Grants[0].Stands || ae.Grants[1].Stands {
			t.Errorf("interleaved %d: grants %+v, want both withdrawn", tc.times, ae.Grants)
		}
		after := s.read(t).Nodes[s.swID].Bindings[s.swEP]
		switch tc.want {
		case link.BindingRestored:
			if !reflect.DeepEqual(after, before.Nodes[s.swID].Bindings[s.swEP]) {
				t.Errorf("restored: switch Binding %d entries, want the %d before", len(after), len(before.Nodes[s.swID].Bindings[s.swEP]))
			}
		default:
			if len(after) != 3 {
				t.Errorf("partial: switch Binding %d entries, want the other client's 3", len(after))
			}
		}
	}
	link.SetBeforeRestore(s.op, nil)

	// A rollback bound too tight to read: the Binding unknown, the grant
	// standing with the withdrawal's error.
	s.setBindings(t, fill(15))
	tight := s.operator(link.Config{RollbackTimeout: time.Nanosecond})
	_, err := tight.Apply(s.ctx, s.plan(t, s.request(onOff, level)), nil)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || ae.Stage != link.StageBinding || ae.Binding != link.BindingUnknown {
		t.Fatalf("tight rollback: %v (%+v), want the Binding unknown", err, ae)
	}
	if len(ae.Grants) != 2 || !ae.Grants[0].Stands || ae.Grants[0].Err == nil {
		t.Errorf("tight rollback: grants %+v, want them standing with the error", ae.Grants)
	}
}

// TestApplyWithdrawsAWriteThatWentOut: an ACL write the light refuses
// after it went out — the plan made on limits the light does not have —
// is withdrawn on that node too, and the Binding is not written.
func TestApplyWithdrawsAWriteThatWentOut(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	limit := int(s.read(t).Nodes[s.ltID].ACL.Limits.EntriesPerFabric)
	for i := 1; i < limit; i++ {
		if err := s.addForeign(0x9000 + uint64(i)); err != nil {
			t.Fatal(err)
		}
	}
	before := s.read(t)
	st := s.read(t)
	st.Nodes[s.ltID].ACL.Limits.EntriesPerFabric = uint16(limit + 1)
	p, err := link.PlanLinks(st, s.request(onOff))
	if err != nil {
		t.Fatal(err)
	}
	rec := &steps{}
	_, err = s.op.Apply(s.ctx, p, rec.record)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrACLFull) || ae.Stage != link.StageACL || ae.Node != s.ltID || ae.Binding != link.BindingUnchanged {
		t.Fatalf("refused ACL: %v (%+v), want ErrACLFull at the light, Binding unchanged", err, ae)
	}
	if !slices.Contains(rec.kinds(), link.StepWithdraw) || slices.Contains(rec.kinds(), link.StepWriteBinding) {
		t.Errorf("steps %v, want the withdrawal and no Binding write", rec.kinds())
	}
	if len(ae.Grants) != 1 || ae.Grants[0].Stands {
		t.Errorf("grants %+v, want the grant listed, not standing", ae.Grants)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the refusal:\n%+v\nwant\n%+v", after, before)
	}
}

// TestApplyOverTwoTargets: the writes go ACL on each light in ascending
// node order, then the Binding — checked on the writes themselves; when
// the second light's write fails before it goes out, the first light's
// grant is withdrawn and the second's is not touched.
func TestApplyOverTwoTargets(t *testing.T) {
	t.Parallel()
	s := newLinkSite2(t)
	lo, hi := s.light, s.light2
	if hi.Node < lo.Node {
		lo, hi = hi, lo
	}
	type write struct {
		stage link.Stage
		node  datatype.NodeID
	}
	var mu sync.Mutex
	var order []write
	link.SetBeforeWrite(s.op, func(st link.Stage, id datatype.NodeID) {
		mu.Lock()
		order = append(order, write{st, id})
		mu.Unlock()
	})
	req := func(c datatype.ClusterID) link.Request {
		return link.Request{Source: s.source, Targets: []link.Target{{Endpoint: s.light, Clusters: []datatype.ClusterID{c}}, {Endpoint: s.light2, Clusters: []datatype.ClusterID{c}}}}
	}
	read := func() link.State {
		st, err := s.op.Read(s.ctx, req(onOff).Query(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	p, err := link.PlanLinks(read(), req(onOff))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.op.Apply(s.ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if want := []write{{link.StageACL, lo.Node}, {link.StageACL, hi.Node}, {link.StageBinding, s.swID}}; !reflect.DeepEqual(order, want) {
		t.Fatalf("writes %v, want %v", order, want)
	}

	// The second light's grant goes in between: its write is stale.
	before := read()
	p, err = link.PlanLinks(before, req(level))
	if err != nil {
		t.Fatal(err)
	}
	if err := client.UpdateFabricScopedList(s.ctx, s.nodes[hi.Node], client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return append(es, acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeManage, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{uint64(s.swID)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](),
		}), nil
	}); err != nil {
		t.Fatal(err)
	}
	between := read()
	rec := &steps{}
	_, err = s.op.Apply(s.ctx, p, rec.record)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageACL || ae.Node != hi.Node || ae.Binding != link.BindingUnchanged {
		t.Fatalf("second light stale: %v (%+v), want ErrStalePlan at node 0x%X", err, ae, hi.Node)
	}
	if len(ae.Grants) != 1 || ae.Grants[0].Grant.Target.Node != lo.Node || ae.Grants[0].Stands {
		t.Errorf("grants %+v, want the first light's withdrawn only", ae.Grants)
	}
	if !slices.Contains(rec.got, link.Step{Kind: link.StepWithdraw, Node: lo.Node}) || slices.Contains(rec.got, link.Step{Kind: link.StepWithdraw, Node: hi.Node}) {
		t.Errorf("steps %+v, want the withdrawal on the first light only", rec.got)
	}
	if after := read(); !reflect.DeepEqual(after, between) {
		t.Errorf("after the failure:\n%+v\nwant\n%+v", after, between)
	}
}
