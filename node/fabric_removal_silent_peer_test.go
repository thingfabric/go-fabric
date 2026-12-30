// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
)

// TestFabricRemovalDoesNotWaitForASilentPeer, on the wire: controller A
// states session intervals of a minute, subscribes, and stops answering while
// a report to it is under way. The removal of A's fabric — by another
// administrator's command, by the host or by a factory reset — completes
// within a few seconds of the site's clock all the same, and the fabric's
// sessions and subscriptions are gone then.
func TestFabricRemovalDoesNotWaitForASilentPeer(t *testing.T) {
	// bound is the most the removal may take on the site's clock.
	const bound = 5 * time.Second
	for _, mode := range []string{"command", "host", "factory reset"} {
		t.Run(mode, func(t *testing.T) {
			site := quietSite(t)
			ctx := parityCtx(t)
			dev := site.AddDevice(fabrictest.Topology{})
			a, err := site.AddController(fabrictest.ControllerOptions{
				FabricID: 0xA, NodeID: 0xA001, Label: "fabric A",
				Sessions: &controller.SessionIntervals{Idle: time.Minute, Active: time.Minute, ActiveThreshold: 4 * time.Second},
			}).Commission(ctx, dev, fabrictest.CommissionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := dev.OpenWindow(ctx, 0); err != nil {
				t.Fatal(err)
			}
			b, err := site.AddController(fabrictest.ControllerOptions{FabricID: 0xB, NodeID: 0xB001, Label: "fabric B"}).Commission(ctx, dev, fabrictest.CommissionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ai := fabricIndexOf(t, a)
			sub, err := fabrictest.Subscribe(ctx, a, interaction.SubscribeRequest{
				Attributes: []im.ConcreteAttributePath{
					lifecycleAttr(0, opcreds.ClusterID, opcreds.AttrFabrics),
				},
				MinIntervalFloor: interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(time.Hour),
				Updated: func(context.Context, *interaction.Report) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(sub.Close)

			// From here on nothing of A's reaches the device.
			from := a.Controller.Addr().String()
			site.Net().Filter(func(d fabrictest.Datagram) bool { return d.From.String() != from })
			// A changed attribute starts the report A leaves unanswered.
			if _, err := fabrictest.Invoke(ctx, b, 0, spec.CustomRequest{Cluster: opcreds.ClusterID, Command: opcreds.CmdUpdateFabricLabel, Fields: opcreds.UpdateFabricLabelRequest{Label: "B again"}}); err != nil {
				t.Fatal(err)
			}
			if err := site.Step(ctx, time.Second); err != nil {
				t.Fatal(err)
			}
			if n := dev.Node().Subscriptions().CountByFabric()[ai]; n != 1 {
				t.Fatalf("fabric A holds %d subscriptions before its removal, want 1", n)
			}

			n := dev.Node()
			before := site.Clock().Now()
			switch mode {
			case "command":
				_, err = fabrictest.Invoke(ctx, b, 0, spec.CustomRequest{Cluster: opcreds.ClusterID, Command: opcreds.CmdRemoveFabric, Fields: opcreds.RemoveFabricRequest{FabricIndex: ai}})
			case "host":
				err = site.Run(ctx, func(ctx context.Context) error {
					return dev.Act(func(n *node.Node) error { return n.RemoveFabric(ctx, ai) })
				})
			default:
				err = dev.FactoryReset(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if took := site.Clock().Now().Sub(before); took > bound {
				t.Errorf("the removal took %v on the clock, want at most %v", took, bound)
			}
			for _, s := range n.Sessions().Sessions() {
				if s.FabricIndex == ai {
					t.Errorf("session %d of the removed fabric is still open", s.SessionID)
				}
			}
			if got := n.Subscriptions().CountByFabric()[ai]; got != 0 {
				t.Errorf("the removed fabric still holds %d subscriptions", got)
			}
		})
	}
}
