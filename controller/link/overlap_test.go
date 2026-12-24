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

	"thingfabric.dev/go-fabric/clock"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
)

func (s *linkSite) mustApply(t *testing.T, req link.Request) {
	t.Helper()
	if _, err := s.op.Apply(s.ctx, s.plan(t, req), nil); err != nil {
		t.Fatal(err)
	}
}

func missing(st link.State) bool { return slices.Contains(kindsOf(link.Evaluate(st)), link.Missing) }

// TestOverlappingOperations: a link of the switch's second endpoint, planned
// on the grant a removal takes away and applied while that runs, waits for
// it and is stale then: it never stands without its grant. One whose context
// ends while it waits writes nothing and leaves nothing held.
func TestOverlappingOperations(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	s.mustApply(t, s.request(onOff))
	second := s.request(onOff)
	second.Source.Endpoint = s.sw2EP
	create := s.plan(t, second)
	if len(create.ACL) != 0 {
		t.Fatalf("plan %+v, want it to rest on the first link's grant", create)
	}
	created := make(chan error, 1)
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		if st != link.StageBinding {
			return
		}
		link.SetBeforeWrite(s.op, nil)
		done := make(chan struct{})
		go func() {
			_, err := s.op.Apply(s.ctx, create, nil)
			created <- err
			close(done)
		}()
		// The removal has both nodes; which one the other waits for is the
		// lower id's.
		for link.Users(s.op, s.swID)+link.Users(s.op, s.ltID) < 3 {
			select {
			case <-done:
				return
			case <-clock.After(clock.System{}, time.Millisecond):
			}
		}
		ended, cancel := context.WithCancel(s.ctx)
		cancel()
		_, err := s.op.Apply(ended, create, nil)
		if ae, ok := errors.AsType[*link.ApplyError](err); !ok || !errors.Is(err, context.Canceled) || ae.Stage != link.StageCheck || ae.Binding != link.BindingUnchanged {
			t.Errorf("cancelled while waiting: %v, want the check cancelled", err)
		}
		if _, err := s.op.Remove(ended, s.links(onOff), nil); !errors.Is(err, context.Canceled) {
			t.Errorf("removal cancelled while waiting: %v", err)
		}
	})
	if _, err := s.op.Remove(s.ctx, s.links(onOff), nil); err != nil {
		t.Fatal(err)
	}
	if err := <-created; !errors.Is(err, link.ErrStalePlan) {
		t.Errorf("the overlapping link: %v, want ErrStalePlan", err)
	}
	if st := s.read(t); missing(st) {
		t.Errorf("a binding stands without its grant: %+v", link.Evaluate(st))
	}
	if n := link.Users(s.op, s.swID) + link.Users(s.op, s.ltID); n != 0 {
		t.Errorf("%d operations still hold the nodes", n)
	}
	s.mustApply(t, second)
}

// TestCrossedOperations: operations that name the same nodes in opposite
// roles end: the nodes are taken in one order.
func TestCrossedOperations(t *testing.T) {
	t.Parallel()
	op := link.New(link.Config{})
	a, b := link.Endpoint{Node: 0x11, Endpoint: 1}, link.Endpoint{Node: 0x22, Endpoint: 1}
	ends := make(chan struct{})
	const rounds = 500
	for _, r := range []link.Link{{Source: a, Target: b}, {Source: b, Target: a}} {
		go func() {
			for range rounds {
				// No node is held: refused, after the locks were taken.
				if _, err := op.Remove(t.Context(), one(r), nil); !errors.Is(err, link.ErrUnknownNode) {
					t.Errorf("%v, want ErrUnknownNode", err)
				}
			}
			ends <- struct{}{}
		}()
	}
	<-ends
	<-ends
	if n := link.Users(op, 0x11) + link.Users(op, 0x22); n != 0 {
		t.Errorf("%d operations still hold the nodes", n)
	}
}

// TestRemovalLooksAgainAfterTheBindingWrite: a binding another controller
// adds on the source's second endpoint while the removal waits to write the
// first keeps its grant; the removal ends stale with its Binding written.
func TestRemovalLooksAgainAfterTheBindingWrite(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	s.mustApply(t, s.request(onOff))
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		if st == link.StageBinding {
			s.setBindingsOn(t, s.sw2EP, []bindingdef.TargetStruct{bindTo(s.ltID, s.ltEP, ptr(onOff))})
		}
	})
	_, err := s.op.Remove(s.ctx, s.links(onOff), nil)
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageACL || ae.Node != s.ltID || ae.Binding != link.BindingWritten || len(ae.Grants) != 1 || !ae.Grants[0].Stands {
		t.Errorf("%v (%+v), want ErrStalePlan at the ACL, the Binding written, the grant standing", err, ae)
	}
	if st := s.read(t); missing(st) || len(st.Nodes[s.swID].Bindings[s.swEP]) != 0 {
		t.Errorf("findings %+v, want the other's binding covered and ours gone", link.Evaluate(st))
	}
	if res, err := s.op.Remove(s.ctx, s.links(onOff), nil); err != nil || res.Binding || len(res.Removed) != 0 {
		t.Errorf("the removal again: %+v %v, want the grant kept", res, err)
	}
}

// TestWithdrawKeepsWhatAnotherBindingNeeds: another controller finds the
// grant of a creation under way, rests the same binding on it and writes it
// first; the creation is stale and leaves the grant.
func TestWithdrawKeepsWhatAnotherBindingNeeds(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	_, err := s.op.Apply(s.ctx, s.plan(t, s.request(onOff, level)), func(st link.Step) {
		if st.Kind == link.StepWriteBinding {
			s.setBindings(t, []bindingdef.TargetStruct{bindTo(s.ltID, s.ltEP, ptr(onOff))})
		}
	})
	ae, ok := errors.AsType[*link.ApplyError](err)
	if !ok || !errors.Is(err, link.ErrStalePlan) || ae.Stage != link.StageBinding || ae.Binding != link.BindingUnchanged || len(ae.Grants) != 2 {
		t.Fatalf("%v (%+v), want ErrStalePlan at the Binding", err, ae)
	}
	if g := ae.Grants[0]; !g.Stands || !errors.Is(g.Err, link.ErrGrantNeeded) {
		t.Errorf("the OnOff grant: %+v, want it left to the other's binding", g)
	}
	if ae.Grants[1].Stands {
		t.Errorf("the Level grant: %+v, want it withdrawn", ae.Grants[1])
	}
	if f := kindsOf(link.Evaluate(s.read(t))); !reflect.DeepEqual(f, []link.FindingKind{link.Covered}) {
		t.Errorf("findings %v, want the other's binding covered and nothing left over", f)
	}
}

// TestRestoreKeepsWhatAnotherAdded: a failed Binding write left the list
// short, and another controller added to it before it is restored: the
// earlier entries come back, the added one stays, the plan's are gone.
func TestRestoreKeepsWhatAnotherAdded(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	earlier, added := bindTo(0x77, 1, ptr(onOff)), bindTo(0x78, 1, ptr(onOff))
	s.setBindings(t, []bindingdef.TargetStruct{earlier})
	p := s.plan(t, s.request(onOff))
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
		if st == link.StageBinding {
			cancel()
		}
	})
	_, err := s.op.Apply(ctx, p, func(st link.Step) {
		if st.Kind == link.StepRestoreBinding {
			s.setBindings(t, []bindingdef.TargetStruct{bindTo(s.ltID, s.ltEP, ptr(onOff)), added})
		}
	})
	if ae, ok := errors.AsType[*link.ApplyError](err); !ok || ae.Binding != link.BindingRestored || len(ae.Grants) != 1 || ae.Grants[0].Stands {
		t.Errorf("%v (%+v), want the list restored and the grant withdrawn", err, ae)
	}
	got := s.read(t).Nodes[s.swID].Bindings[s.swEP]
	if len(got) != 2 || *got[0].Node != 0x77 || *got[1].Node != 0x78 {
		t.Errorf("bindings %+v, want the earlier one and the added one", got)
	}
}

// TestClusterTargetsOfABindingWithoutCluster: a binding without a cluster
// whose target grants only OnOff works through that grant: neither removing
// the OnOff link beside it takes it, nor is it an orphan or removable alone.
func TestClusterTargetsOfABindingWithoutCluster(t *testing.T) {
	t.Parallel()
	s := state([]bindingdef.TargetStruct{bindTo(lightNode, 1, nil), bindTo(lightNode, 1, ptr(onOff))}, administer(), operate(switchNode, target(1, ptr(onOff)), target(2, ptr(onOff))))
	p := mustRemove(t, s, link.Removal{Links: linksTo(light, ptr(onOff))})
	if len(p.RemovedBindings) != 1 || len(p.ACL) != 0 {
		t.Errorf("plan %+v, want the OnOff binding alone", p)
	}
	s = applied(t, s, p)
	f := link.Evaluate(s)
	if len(f) != 2 || f[0].Kind != link.Missing || f[1].Kind != link.Orphan || f[1].Grant.Target.Endpoint != 2 {
		t.Errorf("findings %+v, want the binding missing its grant and only endpoint 2's an orphan", f)
	}
	if _, err := link.PlanRemoval(s, link.Removal{Grants: []link.Grant{{Subject: switchNode, Target: light, Cluster: ptr(onOff)}}}); !errors.Is(err, link.ErrGrantNeeded) {
		t.Errorf("the grant alone: %v, want ErrGrantNeeded", err)
	}
	// With the binding gone the grant goes too.
	if p := mustRemove(t, s, link.Removal{Links: linksTo(light, nil), Grants: []link.Grant{{Subject: switchNode, Target: light, Cluster: ptr(onOff)}}}); len(p.ACL) != 1 || len(p.ACL[0].Removed) != 1 {
		t.Errorf("plan %+v, want the grant gone with the binding", p)
	}
}

// TestUnansweredRemovalIsLookedAt: an ACL write of a removal that ends
// without an answer is not taken for one that changed nothing: the grant's
// outcome is what the node has, or not confirmed when it cannot be asked.
func TestUnansweredRemovalIsLookedAt(t *testing.T) {
	t.Parallel()
	s := newLinkSite(t)
	for _, tc := range []struct {
		name            string
		gone, reachable bool
	}{{"the grant is gone", true, true}, {"the grant stands", false, true}, {"the node cannot be asked", true, false}} {
		s.mustApply(t, s.request(onOff))
		ctx, cancel := context.WithCancel(s.ctx)
		link.SetBeforeWrite(s.op, func(st link.Stage, _ datatype.NodeID) {
			if st != link.StageACL {
				return
			}
			if tc.gone { // as the write would have left it
				s.setACL(t, func(es []acldef.AccessControlEntryStruct) []acldef.AccessControlEntryStruct { return es[:1] })
			}
			if !tc.reachable {
				delete(s.nodes, s.ltID)
			}
			cancel()
		})
		_, err := s.op.Remove(ctx, s.links(onOff), nil)
		cancel()
		link.SetBeforeWrite(s.op, nil)
		s.nodes = map[datatype.NodeID]*client.Node{s.swID: s.sw, s.ltID: s.lt}
		ae, ok := errors.AsType[*link.ApplyError](err)
		if !ok || ae.Stage != link.StageACL || ae.Binding != link.BindingWritten || len(ae.Grants) != 1 {
			t.Fatalf("%s: %v (%+v), want the ACL write failed", tc.name, err, ae)
		}
		g := ae.Grants[0]
		if want := !tc.gone || !tc.reachable; g.Stands != want || errors.Is(g.Err, link.ErrNotConfirmed) == tc.reachable {
			t.Errorf("%s: %+v, want Stands %v", tc.name, g, want)
		}
		if _, err := s.op.Remove(s.ctx, s.links(onOff), nil); err != nil {
			t.Fatal(err)
		}
	}
}
