// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package link_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// linkSite is a fabrictest site with two device nodes on one controller:
// a switch (an OnOffLightSwitch, the Binding's source) and a light.
type linkSite struct {
	ctx           context.Context
	op            *link.Operator
	sw, lt        *client.Node
	swID, ltID    datatype.NodeID
	swEP, ltEP    datatype.EndpointNumber
	source, light link.Endpoint
}

func newLinkSite(t *testing.T) *linkSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	sw, err := device.NewOnOffLightSwitch(ctx, device.Options{StableKey: device.StringKey("switch"), Name: "switch"})
	if err != nil {
		t.Fatal(err)
	}
	lt, err := device.NewOnOffLight(ctx, device.Options{StableKey: device.StringKey("light"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{})
	swDev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{sw}})
	// A discriminator of its own, so the light's discovery does not find
	// the switch.
	ltDev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{lt}, Configure: func(cfg *node.Config) { cfg.Commissioning.Discriminator = fabrictest.DefaultDiscriminator + 1 }})
	ctl := site.AddController(fabrictest.ControllerOptions{})
	s := &linkSite{ctx: ctx}
	if s.sw, err = ctl.CommissionNode(ctx, swDev, client.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	if s.lt, err = ctl.CommissionNode(ctx, ltDev, client.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	swAddr, _ := s.sw.PeerAddress()
	ltAddr, _ := s.lt.PeerAddress()
	s.swID, s.ltID = swAddr.NodeID, ltAddr.NodeID
	s.swEP, _ = sw.EndpointNumber()
	s.ltEP, _ = lt.EndpointNumber()
	s.source = link.Endpoint{Node: s.swID, Endpoint: s.swEP}
	s.light = link.Endpoint{Node: s.ltID, Endpoint: s.ltEP}
	nodes := map[datatype.NodeID]*client.Node{s.swID: s.sw, s.ltID: s.lt}
	s.op = link.New(link.Config{Nodes: func(id datatype.NodeID) (*client.Node, bool) { n, ok := nodes[id]; return n, ok }})
	return s
}

func (s *linkSite) read(t *testing.T) link.State {
	t.Helper()
	st, err := s.op.Read(s.ctx, s.source, s.ltID)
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
	path := client.AttributeAt(s.swEP, bindingdef.ClusterID, bindingdef.AttrBinding)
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
	if l := before.ACL[s.ltID].Limits; l.SubjectsPerEntry == 0 || l.TargetsPerEntry == 0 || l.EntriesPerFabric == 0 {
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
	if f := link.Evaluate(after, s.source); len(f) != 1 || f[0].Kind != link.Covered {
		t.Fatalf("findings %+v, want the link covered", f)
	}
	if p := s.plan(t, s.request(onOff)); !p.Empty() {
		t.Errorf("the second plan %+v, want empty", p)
	}
	if _, err := s.op.Remove(s.ctx, link.Link{Source: s.source, Target: s.light, Cluster: new(onOff)}, nil); err != nil {
		t.Fatal(err)
	}
	restored := s.read(t)
	if !reflect.DeepEqual(restored.Bindings[s.swEP], before.Bindings[s.swEP]) || !reflect.DeepEqual(restored.ACL[s.ltID].Entries, before.ACL[s.ltID].Entries) {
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
		if !reflect.DeepEqual(after.Bindings[s.swEP], before.Bindings[s.swEP]) {
			t.Errorf("held %d: switch Binding %d entries, want the %d before", tc.held, len(after.Bindings[s.swEP]), len(before.Bindings[s.swEP]))
		}
		if !reflect.DeepEqual(after.ACL[s.ltID].Entries, before.ACL[s.ltID].Entries) {
			t.Errorf("held %d: light ACL %+v, want %+v", tc.held, after.ACL[s.ltID].Entries, before.ACL[s.ltID].Entries)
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
	acl := s.read(t).ACL[s.ltID].Entries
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
	if len(after.ACL[s.ltID].Entries) != len(before.ACL[s.ltID].Entries) || !reflect.DeepEqual(after.Bindings[s.swEP], before.Bindings[s.swEP]) {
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

	// A removal whose ACL write is refused as stale — the grant went in
	// between — leaves the Binding removed and names the grant standing
	// as it was planned.
	removal, err := link.PlanRemoval(s.read(t), link.Link{Source: s.source, Target: s.light, Cluster: new(onOff)})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.UpdateFabricScopedList(s.ctx, s.lt, client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return es[:1], nil // the administrator's entry only
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.op.Apply(s.ctx, removal, nil)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageACL || ae.Binding != link.BindingWritten || len(ae.Grants) != 1 || !ae.Grants[0].Stands {
		t.Fatalf("stale removal: %v (%+v), want ErrStalePlan at the ACL with the Binding written", err, ae)
	}
	if got := s.read(t).Bindings[s.swEP]; len(got) != 0 {
		t.Errorf("switch Binding %+v, want the binding removed", got)
	}
}

// TestApplyAwaitsASleepingSource: a write to a source that sleeps reports
// StepAwaitWake first; a cancel during the wait ends the apply with the
// context's error, the Binding unchanged and the grant withdrawn.
func TestApplyAwaitsASleepingSource(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	link.SetAwaits(s.op, func(id datatype.NodeID) bool { return id == s.swID })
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
	limit := int(s.read(t).ACL[s.ltID].Limits.EntriesPerFabric)
	for i := 1; i < limit; i++ {
		if err := s.addForeign(0x9000 + uint64(i)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := link.PlanLinks(s.read(t), s.request(onOff))
	if r, ok := errors.AsType[*link.Refusal](err); !ok || !errors.Is(err, link.ErrACLEntriesExhausted) || r.Needed != limit+1 || r.Limit != limit {
		t.Fatalf("full ACL: %v, want ErrACLEntriesExhausted", err)
	}
	if _, err := s.op.Read(s.ctx, link.Endpoint{Node: 0x99, Endpoint: 1}); !errors.Is(err, link.ErrUnknownNode) {
		t.Errorf("unknown source: %v, want ErrUnknownNode", err)
	}
}
