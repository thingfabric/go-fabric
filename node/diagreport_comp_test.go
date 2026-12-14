// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/onoff"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
)

// The device side's composition report (concept v14 §H row
// `composition`): each reassembly's change, per fabric whether a
// subscription acknowledged a report with the new PartsList, and which
// fabric used what it added or removed
// (notes/reads/2026-12-14-fact-composition-command-report.md §A, §E.3).

// subscribeParts subscribes p to every endpoint's PartsList — a path
// without an endpoint, the shape that receives a new endpoint by report.
func subscribeParts(t *testing.T, p *fabrictest.Pair) {
	t.Helper()
	sub, err := fabrictest.Subscribe(parityCtx(t), p, interaction.SubscribeRequest{
		Attributes:       []im.ConcreteAttributePath{{Cluster: descdef.ClusterID, Attribute: descdef.AttrPartsList, HasCluster: true, HasAttribute: true}},
		MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(60 * time.Second),
		Updated: func(*interaction.Report) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sub.Close)
}

func lamp(t *testing.T, key string) node.Endpoint {
	t.Helper()
	srv, err := onoff.New(onoff.Config{Features: onoffdef.FeatureLighting})
	if err != nil {
		t.Fatal(err)
	}
	return fabrictest.Endpoint(key, device.OnOffLightID, srv)
}

// awaitComposition waits, moving the site's clock, for an on-demand
// composition report want accepts.
func awaitComposition(t *testing.T, site *fabrictest.Site, dev *fabrictest.Device, what string, want func(*diagreport.Report) bool) *diagreport.Report {
	t.Helper()
	var got *diagreport.Report
	if err := site.Eventually(parityCtx(t), what, func() bool {
		r, err := dev.Node().DiagnoseComposition(parityCtx(t))
		got = r
		return err == nil && want(r)
	}); err != nil {
		raw, _ := json.MarshalIndent(got.Composition, "", " ")
		t.Fatalf("%v\n%s", err, raw)
	}
	return got
}

func deliveryOf(r *diagreport.Report, fab datatype.FabricIndex) diagreport.FabricDelivery {
	c := r.Composition.Changes[len(r.Composition.Changes)-1]
	for _, d := range c.Delivery {
		if d.FabricIndex == uint8(fab) {
			return d
		}
	}
	return diagreport.FabricDelivery{}
}

func changed(r *diagreport.Report) bool { return len(r.Composition.Changes) > 0 }

// TestNodeCompositionDelivery: an endpoint added at run time is one
// change with the root's ConfigurationVersion; fabric A, which
// subscribes to every PartsList, acknowledges it and then reads the new
// endpoint (in use), fabric B has no subscription (not delivered) — each
// verdict on its own fabric.
func TestNodeCompositionDelivery(t *testing.T) {
	site, a, _, _, _ := lampPair(t)
	ctx := parityCtx(t)
	if err := a.Device.OpenWindow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	cb := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001})
	b, err := cb.Commission(ctx, a.Device, fabrictest.CommissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ai, bi := fabricIndexOf(t, a), fabricIndexOf(t, b)
	subscribeParts(t, a)
	if r, err := a.Device.Node().DiagnoseComposition(ctx); err != nil || changed(r) {
		t.Fatalf("before any change: %v, %+v", err, r)
	}
	if err := a.Device.Act(func(n *node.Node) error { return n.Aggregator().Add(context.Background(), lamp(t, "lamp2")) }); err != nil {
		t.Fatal(err)
	}
	r := awaitComposition(t, site, a.Device, "fabric A's delivery", func(r *diagreport.Report) bool {
		return changed(r) && deliveryOf(r, ai).State == diagreport.DeliveryDelivered
	})
	c := r.Composition.Changes[len(r.Composition.Changes)-1]
	ep2, ok := a.Device.EndpointOf("lamp2")
	if !ok || len(c.Added) != 1 || c.Added[0] != uint16(ep2) || len(c.Removed) != 0 {
		t.Fatalf("change %+v, want endpoint %d added", c, ep2)
	}
	// An added endpoint does not raise the root's ConfigurationVersion:
	// neither reference does (fact note §A.1); the record shows it as is.
	if c.ConfigurationVersionBefore == 0 || c.ConfigurationVersionAfter != c.ConfigurationVersionBefore {
		t.Errorf("ConfigurationVersion %d → %d, want the served value, unchanged", c.ConfigurationVersionBefore, c.ConfigurationVersionAfter)
	}
	if d := deliveryOf(r, ai); d.Via != "report" || !d.Wildcard || d.Subscriptions != 1 {
		t.Errorf("fabric A %+v", d)
	}
	if d := deliveryOf(r, bi); d.State != diagreport.DeliveryNoSubscription {
		t.Errorf("fabric B %+v, want no-subscription", d)
	}
	if r.Diagnosis.Code != diagreport.CodeCompositionNotDelivered {
		t.Fatalf("code %q, want composition-not-delivered (fabric B); evidence %q", r.Diagnosis.Code, r.Diagnosis.Evidence)
	}
	if _, err := fabrictest.Read(ctx, a, attrPath(ep2, descdef.ClusterID, descdef.AttrDeviceTypeList)); err != nil {
		t.Fatal(err)
	}
	r, err = a.Device.Node().DiagnoseComposition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var useA, useB bool
	for _, u := range r.Composition.Uses {
		useA = useA || (u.FabricIndex == uint8(ai) && u.Endpoint == uint16(ep2) && !u.Removed && u.Op == "read")
		useB = useB || u.FabricIndex == uint8(bi)
	}
	if !useA || useB {
		t.Fatalf("uses %+v: want fabric A's read of %d only", r.Composition.Uses, ep2)
	}
	// B subscribes now: its priming report delivers the change.
	subscribeParts(t, b)
	r = awaitComposition(t, site, a.Device, "fabric B's priming", func(r *diagreport.Report) bool {
		return deliveryOf(r, bi).State == diagreport.DeliveryDelivered
	})
	if d := deliveryOf(r, bi); d.Via != "priming" {
		t.Errorf("fabric B %+v, want delivered by priming", d)
	}
	if r.Diagnosis.Code == diagreport.CodeCompositionNotDelivered {
		t.Errorf("code %q after both fabrics got the change", r.Diagnosis.Code)
	}
}

// TestNodeCompositionStaleEndpointUse: a removal fabric A acknowledged,
// and A still reads the removed endpoint: stale-endpoint-use, likely.
func TestNodeCompositionStaleEndpointUse(t *testing.T) {
	site, a, _, _, ep := lampPair(t)
	ctx := parityCtx(t)
	subscribeParts(t, a)
	if err := a.Device.Act(func(n *node.Node) error {
		return n.Aggregator().Remove(context.Background(), endpoint.StringKey("lamp"))
	}); err != nil {
		t.Fatal(err)
	}
	ai := fabricIndexOf(t, a)
	awaitComposition(t, site, a.Device, "the removal's delivery", func(r *diagreport.Report) bool {
		return changed(r) && deliveryOf(r, ai).State == diagreport.DeliveryDelivered
	})
	_, _ = fabrictest.Read(ctx, a, attrPath(ep, onoffdef.ClusterID, onoffdef.AttrOnOff))
	r, err := a.Device.Node().DiagnoseComposition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r.Diagnosis.Code != diagreport.CodeStaleEndpointUse || !r.Diagnosis.Likely {
		t.Fatalf("diagnosis %+v, want likely stale-endpoint-use", r.Diagnosis)
	}
	if pub := r.Public(); pub.Composition.Changes[0].Before[len(pub.Composition.Changes[0].Before)-1].Key == "lamp" {
		t.Error("the public variant keeps the host key")
	}
}
