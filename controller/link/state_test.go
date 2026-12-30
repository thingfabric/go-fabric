// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// imageUntil is the images' state once ok says it holds what the test waits
// for.
func (s *linkSite) imageUntil(t *testing.T, what string, ok func(link.State) bool) link.State {
	t.Helper()
	var st link.State
	if err := s.site.Eventually(s.ctx, what, func() bool { st = s.op.Image(); return ok(st) }); err != nil {
		t.Fatalf("%v; image %+v", err, st)
	}
	return st
}

func (s *linkSite) setACL(t *testing.T, update func([]acldef.AccessControlEntryStruct) []acldef.AccessControlEntryStruct) {
	t.Helper()
	if err := client.UpdateFabricScopedList(s.ctx, s.lt, client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl), func(es []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		return update(es), nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (s *linkSite) links(clusters ...datatype.ClusterID) link.Removal {
	var r link.Removal
	for _, c := range clusters {
		r.Links = append(r.Links, link.Link{Source: s.source, Target: s.light, Cluster: &c})
	}
	return r
}

// hasImages reports every node's lists in the images.
func hasImages(st link.State) bool {
	for _, n := range st.Nodes {
		if !n.Unknown && (n.Bindings == nil || n.ACL == nil || len(n.UnreadBindings) > 0) {
			return false
		}
	}
	return true
}

// TestImageIsTheState: the images of a paired switch and light say what a
// read of the nodes says, marked, before a link and with one; a plan made
// from them carries the mark and applies.
func TestImageIsTheState(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	st := s.imageUntil(t, "the images", hasImages)
	both := link.Query{Bindings: []datatype.NodeID{s.swID, s.ltID}, ACLs: []datatype.NodeID{s.swID, s.ltID}}
	read, err := s.op.Read(s.ctx, both, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !st.FromImage || read.FromImage {
		t.Errorf("FromImage: image %v, read %v", st.FromImage, read.FromImage)
	}
	if !reflect.DeepEqual(st.Nodes, read.Nodes) {
		t.Errorf("images\n%+v\nread\n%+v", st.Nodes, read.Nodes)
	}
	p, err := link.PlanLinks(st, s.request(onOff))
	if err != nil || !p.FromImage {
		t.Fatalf("plan %+v %v, want one marked FromImage", p, err)
	}
	if _, err := s.op.Apply(s.ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	st = s.imageUntil(t, "the link in the images", func(st link.State) bool {
		return len(st.Nodes[s.swID].Bindings[s.swEP]) == 1 && len(st.Nodes[s.ltID].ACL.Entries) == 2
	})
	if f := link.Evaluate(st); len(f) != 1 || f[0].Kind != link.Covered {
		t.Errorf("findings %+v, want the link covered", f)
	}
}

// TestRemoveSeveralLinks: the links of a source go in one write of its
// Binding and one of the light's ACL; both lists are as before the links.
func TestRemoveSeveralLinks(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	before := s.read(t)
	if _, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff, level, scene)), nil); err != nil {
		t.Fatal(err)
	}
	rec := &steps{}
	res, err := s.op.Remove(s.ctx, s.links(onOff, level, scene), rec.record)
	if err != nil {
		t.Fatal(err)
	}
	if want := []link.StepKind{link.StepRead, link.StepRead, link.StepWriteBinding, link.StepRead, link.StepWriteACL}; !reflect.DeepEqual(rec.kinds(), want) {
		t.Errorf("steps %v, want %v", rec.kinds(), want)
	}
	if !res.Binding || !reflect.DeepEqual(res.ACL, []datatype.NodeID{s.ltID}) || len(res.Removed) != 3 {
		t.Errorf("result %+v, want both lists written, three grants removed", res)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the removal\n%+v\nwant\n%+v", after, before)
	}
	if res, err := s.op.Remove(s.ctx, s.links(onOff, level, scene), nil); err != nil || res.Binding || len(res.ACL) != 0 {
		t.Errorf("the removal again: %+v %v, want nothing written", res, err)
	}
}

// TestRemoveWhatLeftTheFabric: a binding onto a node the controller does not
// hold, and a grant for one, are found in the images and removed; the
// administrator's entry stays. A target the controller holds by the time of
// the apply makes the plan stale.
func TestRemoveWhatLeftTheFabric(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	s.imageUntil(t, "the images", hasImages)
	before := s.read(t)
	gone, ep := datatype.NodeID(0x77), datatype.EndpointNumber(1)
	s.setBindings(t, []bindingdef.TargetStruct{{Node: &gone, Endpoint: &ep}})
	s.setACL(t, func(es []acldef.AccessControlEntryStruct) []acldef.AccessControlEntryStruct {
		e := operate(gone, target(s.ltEP, ptr(onOff)))
		return append(es, e)
	})
	st := s.imageUntil(t, "both ends of the node that left", func(st link.State) bool {
		return reflect.DeepEqual(kindsOf(link.Evaluate(st)), []link.FindingKind{link.TargetUnknown, link.SubjectUnknown})
	})
	f := link.Evaluate(st)
	p, err := link.PlanRemoval(st, link.Removal{Links: []link.Link{f[0].Link}, Grants: []link.Grant{f[1].Grant}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.UnknownTargets, []datatype.NodeID{gone}) {
		t.Errorf("unknown targets %v, want the node that left", p.UnknownTargets)
	}

	s.nodes[gone] = s.lt
	_, err = s.op.Apply(s.ctx, p, nil)
	if ae, ok := errors.AsType[*link.ApplyError](err); !ok || ae.Stage != link.StageCheck || ae.Binding != link.BindingUnchanged {
		t.Fatalf("the node is back: %v, want a refusal before the first write", err)
	}
	delete(s.nodes, gone)

	res, err := s.op.Apply(s.ctx, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.UnknownTargets, []datatype.NodeID{gone}) || !reflect.DeepEqual(res.Removed, []link.Grant{f[1].Grant}) {
		t.Errorf("result %+v, want the target that could not be looked at and the grant removed", res)
	}
	if res, err := s.op.Remove(s.ctx, link.Removal{Links: []link.Link{f[0].Link}}, nil); err != nil || !reflect.DeepEqual(res.UnknownTargets, []datatype.NodeID{gone}) {
		t.Errorf("the removal again: %+v %v, want the target still named", res, err)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the removal\n%+v\nwant\n%+v", after, before)
	}
}

// TestStaleStateWritesNothing: a plan whose State is behind the nodes in a
// list the plan itself would not write is refused before the first write —
// a removal whose grant another binding needs by now, a binding whose grant
// is gone, a grant whose binding is gone.
func TestStaleStateWritesNothing(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	wide := link.Request{Source: s.source, Targets: []link.Target{{Endpoint: s.light, AllClusters: true}}}
	if _, err := s.op.Apply(s.ctx, s.plan(t, wide), nil); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, p link.Plan, err error, node datatype.NodeID) {
		t.Helper()
		if err != nil || p.Empty() {
			t.Fatalf("%s: plan %+v %v", what, p, err)
		}
		before := s.read(t)
		_, err = s.op.Apply(s.ctx, p, nil)
		ae, ok := errors.AsType[*link.ApplyError](err)
		if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageCheck || ae.Node != node || ae.Binding != link.BindingUnchanged {
			t.Errorf("%s: %v (%+v), want ErrStalePlan before the first write", what, err, ae)
		}
		if after := s.read(t); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: wrote\n%+v\nwant\n%+v", what, after, before)
		}
	}
	wideLink := one(link.Link{Source: s.source, Target: s.light})

	// Removing the endpoint-wide link drops its grant, on which a binding
	// added since rests.
	p, err := link.PlanRemoval(s.read(t), wideLink)
	s.setBindings(t, []bindingdef.TargetStruct{bindTo(s.ltID, s.ltEP, nil), bindTo(s.ltID, s.ltEP, ptr(onOff))})
	refused("the grant is needed by now", p, err, s.ltID)

	// A Level link under the endpoint-wide grant plans no grant; the grant
	// goes.
	p, err = link.PlanLinks(s.read(t), s.request(level))
	if len(p.ACL) != 0 {
		t.Fatalf("plan %+v, want the binding alone", p)
	}
	s.setACL(t, func(es []acldef.AccessControlEntryStruct) []acldef.AccessControlEntryStruct { return es[:1] })
	refused("the grant is gone", p, err, s.ltID)

	// The OnOff binding stands without its grant: a repair; the binding goes.
	p, err = link.PlanLinks(s.read(t), s.request(onOff))
	if len(p.AddedBindings) != 0 {
		t.Fatalf("plan %+v, want the grant alone", p)
	}
	s.setBindings(t, nil)
	refused("the binding is gone", p, err, s.swID)
}

// TestStepsOfSleepyNodes: a read and an apply report the wait for a LIT node
// with its expected Check-In and the end of the hold, and for another node
// that sleeps the end of the attempt — over the read and the write of an
// update — neither later than the context's deadline. A cancel during the
// wait of a removal leaves everything as it was, and says so.
func TestStepsOfSleepyNodes(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	expected := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	kind := client.DeliverHeld
	link.SetDelivery(s.op, func(id datatype.NodeID) client.Delivery {
		if id == s.swID {
			return client.Delivery{Kind: kind, CheckIn: expected, Limit: 10 * time.Second}
		}
		return client.Delivery{Kind: client.DeliverNow, Limit: time.Second}
	})
	stepOf := func(rec *steps, k link.StepKind) link.Step {
		t.Helper()
		i := slices.Index(rec.kinds(), k)
		if i < 0 {
			t.Fatalf("steps %v, want %v among them", rec.kinds(), k)
		}
		return rec.got[i]
	}
	// The operator runs on the system clock here.
	within := func(what string, got, from time.Time, d time.Duration) {
		t.Helper()
		if got.Before(from.Add(d)) || got.After(time.Now().Add(d)) {
			t.Errorf("%s: deadline %v, want %v from the step", what, got, d)
		}
	}

	rec, from := &steps{}, time.Now()
	if _, err := s.op.Read(s.ctx, s.request(onOff).Query(), rec.record); err != nil {
		t.Fatal(err)
	}
	if want := []link.StepKind{link.StepRead, link.StepAwaitWake, link.StepRead}; !reflect.DeepEqual(rec.kinds(), want) {
		t.Errorf("steps %v, want %v", rec.kinds(), want)
	}
	held := stepOf(rec, link.StepAwaitWake)
	if held.Node != s.swID || !held.CheckIn.Equal(expected) {
		t.Errorf("step %+v, want the switch's wait with its expected Check-In", held)
	}
	within("the hold", held.Deadline, from, 10*time.Second)

	kind = client.DeliverSleepy
	rec, from = &steps{}, time.Now()
	if _, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff)), rec.record); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(rec.kinds(), link.StepAwaitWake) {
		t.Errorf("steps %v: a node nothing waits for is not awaited", rec.kinds())
	}
	sleepy := stepOf(rec, link.StepSleepyNode)
	if sleepy.Node != s.swID || !sleepy.CheckIn.IsZero() {
		t.Errorf("step %+v, want the switch without an expected Check-In", sleepy)
	}
	within("the attempt", sleepy.Deadline, from, 20*time.Second)

	kind = client.DeliverHeld
	before := s.read(t)
	p, err := link.PlanRemoval(before, s.links(onOff))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	end, _ := ctx.Deadline()
	rec = &steps{}
	_, err = s.op.Apply(ctx, p, func(st link.Step) {
		rec.record(st)
		if st.Kind == link.StepAwaitWake {
			cancel()
		}
	})
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, context.Canceled) || ae.Stage != link.StageCheck || ae.Node != s.swID || ae.Binding != link.BindingUnchanged || len(ae.Grants) != 1 || !ae.Grants[0].Stands {
		t.Fatalf("cancelled wait: %v (%+v), want the check cancelled, nothing changed", err, ae)
	}
	if got := stepOf(rec, link.StepAwaitWake).Deadline; !got.Equal(end) {
		t.Errorf("deadline %v, want the context's %v", got, end)
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the cancel\n%+v\nwant\n%+v", after, before)
	}
}

// TestRemovalRestoresAFailedBindingWrite: a removal whose Binding write ends
// without an answer reports the list restored or unchanged and the grant
// standing, and touches no ACL.
func TestRemovalRestoresAFailedBindingWrite(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	if _, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff, level)), nil); err != nil {
		t.Fatal(err)
	}
	before := s.read(t)
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		if st == link.StageBinding {
			cancel()
		}
	})
	rec := &steps{}
	_, err := s.op.Remove(ctx, s.links(onOff, level), rec.record)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, context.Canceled) || ae.Stage != link.StageBinding || (ae.Binding != link.BindingRestored && ae.Binding != link.BindingUnchanged) {
		t.Fatalf("%v (%+v), want the cancelled Binding write, the list as before", err, ae)
	}
	if len(ae.Grants) != 2 || !ae.Grants[0].Stands || !ae.Grants[1].Stands || slices.Contains(rec.kinds(), link.StepWriteACL) {
		t.Errorf("grants %+v, steps %v, want both grants standing and no ACL write", ae.Grants, rec.kinds())
	}
	if after := s.read(t); !reflect.DeepEqual(after, before) {
		t.Errorf("after the failure\n%+v\nwant\n%+v", after, before)
	}
}

// TestImageOfOtherFabricsEntries: what an image cannot attribute to the
// controller's fabric is not known rather than read as the fabric's.
func TestImageOfOtherFabricsEntries(t *testing.T) {
	t.Parallel()
	mine := operate(switchNode, target(1, nil))
	theirs := mine
	theirs.FabricIndex = 2
	bare := mine
	bare.FabricIndex = 0
	index := func(e acldef.AccessControlEntryStruct) datatype.FabricIndex { return e.FabricIndex }
	for _, tc := range []struct {
		name string
		list []acldef.AccessControlEntryStruct
		own  datatype.FabricIndex
		want []acldef.AccessControlEntryStruct
		ok   bool
	}{
		{"both fabrics'", []acldef.AccessControlEntryStruct{theirs, mine}, 1, []acldef.AccessControlEntryStruct{mine}, true},
		{"an entry without a fabric", []acldef.AccessControlEntryStruct{mine, bare}, 1, nil, false},
		{"our index not known", []acldef.AccessControlEntryStruct{mine}, 0, nil, false},
		{"none", nil, 0, []acldef.AccessControlEntryStruct{}, true},
	} {
		if got, ok := link.OfFabric(tc.list, tc.own, index); ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// TestReadACLSaysTheFabric: an ACL with an entry that leaves out its
// FabricIndex is an error, not the entries of a fabric.
func TestReadACLSaysTheFabric(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	spec.List[acldef.AccessControlEntryStruct]{operate(switchNode, target(1, nil))}.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		t.Fatal(err)
	}
	acl := func() (link.NodeACL, error) {
		return link.DecodeACL(spec.AttributeValues{Cluster: acldef.Definition(versiontest.Profile()), Nodes: map[datatype.AttributeID]spec.Node{acldef.AttrAcl: n}})
	}
	if got, err := acl(); err != nil || len(got.Entries) != 1 {
		t.Fatalf("the ACL as reported: %+v, %v", got, err)
	}
	entry := &n.Children[0]
	entry.Children = slices.DeleteFunc(entry.Children, func(c spec.Node) bool { return c.El.Tag == tlv.ContextTag(254) })
	if got, err := acl(); err == nil {
		t.Errorf("an entry without its FabricIndex: %+v, want an error", got.Entries)
	}
	// The decoder takes any index of a reported entry; the ACL does not.
	for _, index := range []uint64{0, 255} {
		entry.Children = append(entry.Children, spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Tag: tlv.ContextTag(254), Uint: index}})
		n = spec.Received(n, spec.InReport)
		entry = &n.Children[0]
		if got, err := acl(); err == nil {
			t.Errorf("an entry of fabric index %d: %+v, want an error", index, got.Entries)
		}
		entry.Children = entry.Children[:len(entry.Children)-1]
	}
}
