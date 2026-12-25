// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
)

// TestSubscribeOverPASE: a commissioner subscribes on the PASE session it
// holds before AddNOC: the priming report and the report of a later change
// arrive. Every PASE session has the same peer address, without a fabric and
// a node, so a subscription that replaces the peer's closes the one another
// PASE session holds, and one that keeps them leaves it.
func TestSubscribeOverPASE(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	first := site.UncommissionedPair(fabrictest.PairOptions{})
	label := rootAttr(basicinfo.ClusterID, basicinfo.AttrNodeLabel)
	p, err := first.Controller.PASE(ctx, first.Device)
	if err != nil {
		t.Fatal(err)
	}
	labels := make(chan string, 16)
	closed := make(chan struct{})
	sub, err := fabrictest.Subscribe(ctx, p, interaction.SubscribeRequest{
		Attributes: []im.ConcreteAttributePath{label}, MinIntervalFloor: interaction.Interval(time.Second), MaxIntervalCeiling: interaction.Interval(time.Hour),
		Updated: func(_ context.Context, r *interaction.Report) error {
			if v, ok := r.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel); ok {
				labels <- v.El.String
			}
			return nil
		},
		Closed: func(context.Context) { close(closed) },
	})
	if err != nil {
		t.Fatalf("Subscribe over PASE: %v", err)
	}
	if peer := sub.Peer(); peer.FabricIndex != 0 || peer.NodeID != 0 {
		t.Errorf("the subscription's peer is %+v, want no fabric and no node", peer)
	}
	<-labels // the priming report
	if err := fabrictest.Write(ctx, p, label, stringValue("over PASE")); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := site.Eventually(ctx, "the report of the new label", func() bool {
		select {
		case got = <-labels:
		default:
		}
		return got == "over PASE"
	}); err != nil {
		t.Fatal(err)
	}

	// Another device, over a PASE session of the same controller.
	second, err := first.Controller.PASE(ctx, site.UncommissionedPair(fabrictest.PairOptions{}).Device)
	if err != nil {
		t.Fatal(err)
	}
	subscribe := func(replace bool) {
		t.Helper()
		if _, err := fabrictest.Subscribe(ctx, second, interaction.SubscribeRequest{
			Attributes: []im.ConcreteAttributePath{label}, ReplaceSubscriptions: replace,
			Updated: func(context.Context, *interaction.Report) error { return nil },
		}); err != nil {
			t.Fatal(err)
		}
	}
	subscribe(false)
	select {
	case <-closed:
		t.Fatal("a subscription that keeps the others closed one")
	default:
	}
	subscribe(true)
	if err := site.Eventually(ctx, "the end of the replaced subscription", func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n := len(fabrictestseam.ControllerOf(first.Controller).Subscriptions().Active()); n != 1 {
		t.Errorf("%d subscriptions are active, want the last", n)
	}
}
