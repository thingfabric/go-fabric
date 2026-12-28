// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// Attributes of the light's OnOff the cases move.
const (
	attrA datatype.AttributeID = 0x0000
	attrB datatype.AttributeID = 0x4001
	attrC datatype.AttributeID = 0x4002
)

// light is a whole report of a node with an OnOff light on endpoint 1 whose
// attributes A, B and C hold a, b and c.
func light(version uint32, a, b, c uint64) *report {
	r := &report{}
	r.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID), clBasicInfo}, 1)
	r.endpoint(1, []uint64{dtOnOffLight}, []uint32{uint32(descriptor.ClusterID)})
	for i := range r.r.Attributes {
		at := &r.r.Attributes[i]
		if at.Path.Endpoint == 1 && at.Path.Attribute == descriptor.AttrServerList {
			at.Value = listNode(uint64(descriptor.ClusterID), uint64(onoff.ClusterID))
		}
	}
	r.r.Attributes = append(r.r.Attributes, onOffWhole(version, a, b, c).r.Attributes...)
	return r
}

// onOffWhole is the light's OnOff cluster whole, at version.
func onOffWhole(version uint32, a, b, c uint64) *report {
	r := (&report{}).cluster(1, onoff.ClusterID, 0, map[datatype.AttributeID]spec.Node{attrA: uintNode(a), attrB: uintNode(b), attrC: uintNode(c)})
	for i := range r.r.Attributes {
		r.r.Attributes[i].DataVersion = new(datatype.DataVersion(version))
	}
	return r
}

// overtaking drives one node's reads and reports by hand.
type overtaking struct {
	*testing.T
	n  *Node
	st *MemoryStore
}

func newOvertaking(t *testing.T) *overtaking {
	t.Helper()
	st := &MemoryStore{}
	n, _, _ := testNode(t, st)
	o := &overtaking{T: t, n: n, st: st}
	o.report(light(10, 1, 1, 1))
	return o
}

// report applies r as a subscription's report.
func (o *overtaking) report(r *report) {
	o.Helper()
	o.n.applyDeferred(context.Background(), wildcard, &r.r, false, nil)
	o.n.jobs.wait()
}

// begin starts a read; the function it returns applies the read's answer and
// ends it.
func (o *overtaking) begin(sc scope) func(r *report) {
	in := o.n.beginRead(o.n.s, o.n.s.epoch)
	return func(r *report) {
		o.n.applyIn(context.Background(), sc, &r.r, false, in)
		o.n.jobs.wait()
		o.n.endRead(in)
	}
}

// holds checks the light's OnOff in the image and in what a restart loads
// from the store: its values by attribute, and its version, 0 for none.
func (o *overtaking) holds(version uint32, want map[datatype.AttributeID]uint64) {
	o.Helper()
	restarted, _, _ := testNode(o.T, o.st)
	for name, n := range map[string]*Node{"image": o.n, "image after a restart": restarted} {
		c := n.Endpoint(1).Cluster(onoff.ClusterID)
		if c == nil {
			o.Errorf("%s: no OnOff cluster", name)
			continue
		}
		for _, id := range []datatype.AttributeID{attrA, attrB, attrC} {
			v, ok := c.Value(id)
			w, wanted := want[id]
			if ok != wanted || ok && v.El.Uint != w {
				o.Errorf("%s: attribute %#x is %d (%t), want %d (%t)", name, uint32(id), v.El.Uint, ok, w, wanted)
			}
		}
		got, known := c.Version()
		if known != (version != 0) || known && uint32(got) != version {
			o.Errorf("%s: version %d (%t), want %d", name, got, known, version)
		}
	}
}

// hasOnOff: the image has the light's OnOff, exposed or not.
func (o *overtaking) hasOnOff() bool {
	o.n.mu.RLock()
	defer o.n.mu.RUnlock()
	return o.n.s.holds(1, onoff.ClusterID)
}

// oneAttribute is the scope of a read of the light's attribute A alone.
func oneAttribute() scope {
	return newScope([]im.ConcreteAttributePath{{Endpoint: 1, Cluster: onoff.ClusterID, Attribute: attrA, HasEndpoint: true, HasCluster: true, HasAttribute: true}}, false)
}

// TestReadDoesNotUndoTheReportThatOvertookIt: a value a subscription
// report brought after a read's request left outlasts that read's answer, in
// the image and in the store (BD-Matter-ClientCache-ReportBeforeRead).
func TestReadDoesNotUndoTheReportThatOvertookIt(t *testing.T) {
	t.Parallel()
	a := func(v uint64, version uint32) *report {
		return (&report{}).attr(1, onoff.ClusterID, attrA, uintNode(v), version)
	}
	// listing is a report of the OnOff AttributeList without the attribute C.
	listing := func(version uint32) *report {
		return (&report{}).attr(1, onoff.ClusterID, spec.AttrAttributeList, listNode(uint64(attrA), uint64(attrB),
			uint64(spec.AttrClusterRevision), uint64(spec.AttrFeatureMap), uint64(spec.AttrAttributeList), uint64(spec.AttrAcceptedCommandList), uint64(spec.AttrGeneratedCommandList)), version)
	}

	t.Run("a read of the whole cluster keeps the report's value and version, and brings the others", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(a(2, 20))
		answer(onOffWhole(19, 1, 5, 6))
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 2, attrB: 5, attrC: 6})
	})

	t.Run("an answer without a version leaves the report's", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(a(2, 20))
		old := onOffWhole(19, 1, 5, 6)
		for i := range old.r.Attributes {
			old.r.Attributes[i].DataVersion = nil
		}
		answer(old)
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 2, attrB: 5, attrC: 6})
	})

	t.Run("a read of the single attribute", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(oneAttribute())
		o.report(a(2, 20))
		answer(a(1, 19))
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 2, attrB: 1, attrC: 1})
	})

	for name, version := range map[string]uint32{"a lower version, as after a restart of the device": 3, "the same version": 20} {
		t.Run("a read that starts after the report counts, with "+name, func(t *testing.T) {
			t.Parallel()
			o := newOvertaking(t)
			o.report(a(2, 20))
			o.begin(wildcard)(onOffWhole(version, 7, 8, 9))
			o.holds(version, map[datatype.AttributeID]uint64{attrA: 7, attrB: 8, attrC: 9})
		})
	}

	t.Run("a read that starts after the report counts beside one that started before it", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		first := o.begin(wildcard)
		o.report(a(2, 20))
		second := o.begin(wildcard)
		second(onOffWhole(21, 7, 8, 9))
		first(a(1, 19))
		o.holds(21, map[datatype.AttributeID]uint64{attrA: 7, attrB: 8, attrC: 9})
	})

	t.Run("a deleted attribute does not come back", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(listing(20)) // prunes C
		answer(onOffWhole(19, 5, 6, 7))
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 5, attrB: 6})
	})

	t.Run("an older AttributeList prunes nothing", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		o.report(listing(11)) // the light starts without C
		o.report((&report{}).attr(1, onoff.ClusterID, attrC, uintNode(4), 12))
		answer := o.begin(wildcard)
		whole := onOffWhole(20, 1, 1, 4).r.Attributes // its list names C
		for i := range whole {
			if whole[i].Path.Attribute == spec.AttrAttributeList {
				o.report((&report{}).attr(1, onoff.ClusterID, spec.AttrAttributeList, whole[i].Value, 20))
			}
		}
		answer(listing(19))
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 1, attrB: 1, attrC: 4})
		if got := len(o.n.Endpoint(1).Cluster(onoff.ClusterID).AttributeList()); got != 8 {
			t.Errorf("the cluster lists %d attributes, want the report's 8", got)
		}
	})

	t.Run("a removed cluster does not come back", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report((&report{}).attr(1, descriptor.ClusterID, descriptor.AttrServerList, listNode(uint64(descriptor.ClusterID)), 20))
		answer(light(10, 1, 1, 1))
		if o.hasOnOff() {
			t.Error("the older answer brought the cluster back")
		}
	})

	t.Run("a removed endpoint does not come back", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report((&report{}).attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(), 20))
		answer(light(10, 1, 1, 1))
		o.n.mu.RLock()
		defer o.n.mu.RUnlock()
		if o.n.s.endpoints[1] != nil {
			t.Error("the older answer brought the endpoint back")
		}
	})

	// serverList and partsList are reports of a Descriptor list alone.
	serverList := func(version uint32, clusters ...uint64) *report {
		return (&report{}).attr(1, descriptor.ClusterID, descriptor.AttrServerList, listNode(clusters...), version)
	}
	partsList := func(version uint32, parts ...uint64) *report {
		return (&report{}).attr(0, descriptor.ClusterID, descriptor.AttrPartsList, listNode(parts...), version)
	}
	const attrNew datatype.AttributeID = 0x4003 // the image never held it

	t.Run("a removed cluster does not come back by a value the image did not hold", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(serverList(20, uint64(descriptor.ClusterID)))
		answer((&report{}).attr(1, onoff.ClusterID, attrNew, uintNode(1), 10))
		if o.hasOnOff() {
			t.Error("the older answer brought the cluster back")
		}
	})

	t.Run("a removed endpoint does not come back by a cluster the image did not hold", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(newScope([]im.ConcreteAttributePath{{Endpoint: 1, HasEndpoint: true}}, false))
		o.report(partsList(20))
		answer((&report{}).attr(1, 0x0003, 0, uintNode(1), 10))
		o.n.mu.RLock()
		defer o.n.mu.RUnlock()
		if o.n.s.endpoints[1] != nil {
			t.Error("the older answer brought the endpoint back")
		}
	})

	t.Run("a cluster a later report brings back takes nothing of the time before", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(serverList(20, uint64(descriptor.ClusterID)))
		back := serverList(21, uint64(descriptor.ClusterID), uint64(onoff.ClusterID))
		back.r.Attributes = append(back.r.Attributes, onOffWhole(21, 2, 3, 4).r.Attributes...)
		o.report(back)
		old := onOffWhole(10, 1, 1, 1)
		old.attr(1, onoff.ClusterID, attrNew, uintNode(1), 10)
		answer(old)
		o.holds(21, map[datatype.AttributeID]uint64{attrA: 2, attrB: 3, attrC: 4})
		if _, ok := o.n.Endpoint(1).Cluster(onoff.ClusterID).Value(attrNew); ok {
			t.Error("a value of before the removal is in the cluster that came back")
		}
		o.begin(wildcard)(onOffWhole(22, 7, 8, 9))
		o.holds(22, map[datatype.AttributeID]uint64{attrA: 7, attrB: 8, attrC: 9})
	})

	t.Run("an answer left with nothing makes no empty cluster", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		first := o.begin(oneAttribute())
		o.report(a(2, 20))
		o.begin(wildcard)(serverList(21, uint64(descriptor.ClusterID))) // a read removes the cluster
		first(a(1, 19))
		if o.hasOnOff() {
			t.Error("the overtaken answer made the cluster again")
		}
	})

	t.Run("an older AttributeList leaves an attribute a report brought", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		o.report(listing(11)) // the light starts without C
		answer := o.begin(wildcard)
		o.report((&report{}).attr(1, onoff.ClusterID, attrC, uintNode(4), 20)) // and gains it, its list still to come
		old := listing(19)
		old.attr(1, onoff.ClusterID, attrB, uintNode(5), 19)
		answer(old)
		c := o.n.Endpoint(1).Cluster(onoff.ClusterID)
		if v, ok := c.Value(attrC); !ok || v.El.Uint != 4 {
			t.Errorf("attribute C is %d (%t), want the report's 4", v.El.Uint, ok)
		}
		if v, _ := c.Value(attrB); v.El.Uint != 5 {
			t.Errorf("attribute B is %d, want the answer's 5", v.El.Uint)
		}
		if v, _ := c.Version(); v != 20 {
			t.Errorf("version %d, want the report's 20", v)
		}
	})

	t.Run("the whole report of a new subscription leaves nothing to the read", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(light(20, 2, 3, 4))
		old := light(19, 5, 6, 7)
		n := len(old.r.Attributes)
		answer(old)
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 2, attrB: 3, attrC: 4})
		if len(old.r.Attributes) != n {
			t.Errorf("the caller's report has %d attributes, want its %d", len(old.r.Attributes), n)
		}
	})

	t.Run("without a subscription the last answer counts", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		first, second := o.begin(wildcard), o.begin(wildcard)
		second(onOffWhole(21, 7, 8, 9))
		first(onOffWhole(20, 4, 5, 6))
		o.holds(20, map[datatype.AttributeID]uint64{attrA: 4, attrB: 5, attrC: 6})
	})

	t.Run("a change of the fabric filter still takes the version", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(a(2, 20))
		for _, filtered := range []bool{false, true} {
			if _, err := o.n.adoptFabricFilter(context.Background(), filtered); err != nil {
				t.Fatal(err)
			}
		}
		answer(onOffWhole(19, 1, 5, 6))
		o.holds(0, map[datatype.AttributeID]uint64{attrA: 2, attrB: 5, attrC: 6})
	})

	t.Run("a later report brings everything together", func(t *testing.T) {
		t.Parallel()
		o := newOvertaking(t)
		answer := o.begin(wildcard)
		o.report(a(2, 20))
		answer(onOffWhole(19, 1, 5, 6))
		o.report(a(3, 21))
		o.holds(21, map[datatype.AttributeID]uint64{attrA: 3, attrB: 5, attrC: 6})
	})
}

// TestAnswerAfterEraseIsDropped: an answer that comes when its node was erased
// changes neither the new image nor the store.
func TestAnswerAfterEraseIsDropped(t *testing.T) {
	t.Parallel()
	o := newOvertaking(t)
	answer := o.begin(wildcard)
	if err := o.n.Erase(context.Background()); err != nil {
		t.Fatal(err)
	}
	answer(light(10, 1, 1, 1))
	o.n.mu.RLock()
	defer o.n.mu.RUnlock()
	if n := len(o.n.s.endpoints); n != 1 || len(o.n.s.endpoints[0].clusters) != 0 {
		t.Errorf("the erased node has %d endpoints, its root %d clusters, want the empty root", n, len(o.n.s.endpoints[0].clusters))
	}
	if eps, _ := o.st.Load(context.Background(), "n"); len(eps) != 0 {
		t.Errorf("the store holds %d endpoints of the erased node", len(eps))
	}
}

// TestReportStampsEndWithTheReads: stamps exist only while a read that
// may need them is under way.
func TestReportStampsEndWithTheReads(t *testing.T) {
	t.Parallel()
	o := newOvertaking(t)
	stamps := func(when string, want int) {
		t.Helper()
		if got := len(o.n.s.stamps.at); got != want {
			t.Errorf("%s: %d stamps, want %d", when, got, want)
		}
	}
	touch := func(id datatype.AttributeID) {
		o.report((&report{}).attr(1, onoff.ClusterID, id, uintNode(2), 20))
	}
	stamps("no read", 0)
	first := o.begin(wildcard)
	touch(attrA)
	stamps("one read", 1)
	second := o.begin(wildcard)
	touch(attrB)
	stamps("two reads", 2)
	first(new(report))
	stamps("the older read ended", 1)
	second(new(report))
	stamps("both ended", 0)
	touch(attrC)
	stamps("no read again", 0)
}

// TestReadsAndReportsTogether: reads and reports run against each other;
// reports count A up, and an answer states the count of before its request.
func TestReadsAndReportsTogether(t *testing.T) {
	t.Parallel()
	o := newOvertaking(t)
	const rounds = 300
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range uint64(rounds) {
			r := (&report{}).attr(1, onoff.ClusterID, attrA, uintNode(i+2), uint32(i+20)) //nolint:gosec // a small test count
			o.n.applyDeferred(context.Background(), wildcard, &r.r, false, nil)
		}
	})
	for range 3 {
		wg.Go(func() {
			for range rounds {
				o.n.mu.RLock()
				s, e := o.n.s, o.n.s.epoch
				o.n.mu.RUnlock()
				in := o.n.beginRead(s, e)
				v, _ := o.n.Endpoint(1).Cluster(onoff.ClusterID).Value(attrA)
				before := v.El.Uint
				r := (&report{}).attr(1, onoff.ClusterID, attrA, uintNode(before), 1)
				o.n.applyIn(context.Background(), oneAttribute(), &r.r, false, in)
				o.n.endRead(in)
			}
		})
	}
	wg.Wait()
	o.n.jobs.wait()
	o.holds(rounds+19, map[datatype.AttributeID]uint64{attrA: rounds + 1, attrB: 1, attrC: 1})
	if len(o.n.s.stamps.at) != 0 || len(o.n.s.stamps.reads) != 0 {
		t.Errorf("%d stamps and %d reads are left", len(o.n.s.stamps.at), len(o.n.s.stamps.reads))
	}
}
