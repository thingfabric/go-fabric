// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestLeaveOfPrimingReportReactedLate: a Leave the device holds from
// before commissioning arrives in the default subscription's priming
// report and is ignored, also when its reaction runs only after the
// subscription became established. The reaction runs on a goroutine of
// its own after the report's hooks ran on the node's job queue; under a
// loaded scheduler it ran late, saw an active subscription, and deleted
// the node it had just commissioned — the default subscription never
// came up again (issue #628, the CI failure of TestClientNodeParity's
// leave-event case). The case keeps the registry's reaction to the event and
// runs it once the subscription is active, the interleaving that run had.
func TestLeaveOfPrimingReportReactedLate(t *testing.T) {
	t.Parallel()
	site := quietSite(t)
	p := site.UncommissionedPair(fabrictest.PairOptions{})
	reg := p.Controller.Registry()
	late := make(chan func(), 1)
	ctx := parityCtx(t)
	reg.OnNodeEvent(func(_ context.Context, n *client.Node, e client.RecordedEvent) {
		if e.Path.Cluster != basicinformation.ClusterID || e.Path.Event != basicinformation.EventLeave {
			return
		}
		select {
		case late <- client.LateReaction(reg, n, e):
		default:
		}
	})
	if err := p.Device.Act(func(n *node.Node) error {
		n.Root().BasicInformation.EmitLeave(context.Background(), 1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n, err := p.Controller.CommissionNode(ctx, p.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
	if err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the default subscription", n.SubscriptionActive); err != nil {
		t.Fatal(err)
	}
	select {
	case react := <-late:
		react()
	case <-ctx.Done():
		t.Fatal("no Leave reached the registry")
	}
	client.WaitRegistry(reg)
	if reg.Get(n.ID()) == nil || reg.Size() != 1 {
		t.Fatalf("a stale Leave of the priming report deleted the node (registry size %d)", reg.Size())
	}
	if !n.SubscriptionActive() {
		t.Fatal("the default subscription is not active")
	}
}
