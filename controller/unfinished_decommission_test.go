// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/tracing/tracetest"
)

// TestControllerNamesAnUnfinishedDecommission: a controller closed while a
// device is told to leave finds the node at its next start, lists it, marks
// it in the inventory and does not start it; taken back, it is a node as any.
func TestControllerNamesAnUnfinishedDecommission(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	rec := tracetest.New(t)
	cfg.Tracer = rec
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	var first, second *controller.Controller
	run(func(ctx context.Context) (err error) { first, err = controller.New(ctx, cfg); return err })
	run(func(ctx context.Context) error {
		_, err := first.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	n := first.Nodes()[0]
	if len(first.UnfinishedDecommissions()) != 0 || first.Inventory()[0].DecommissionUnfinished {
		t.Fatal("a paired node is unfinished")
	}
	site.Net().Filter(func(d fabrictest.Datagram) bool { return !d.To.IP.Equal(dev.Addr().IP) || d.To.Port != dev.Addr().Port })
	invokes := len(rec.Named(contract.SpanIMInvoke))
	reg, ended := first.Registry(), make(chan struct{})
	go func() { _ = reg.Decommission(context.Background(), n); close(ended) }()
	// Not n.DecommissionUnfinished: the node says so while its note is being
	// stored, before the command goes out, and a controller closed then has
	// told the device nothing (client.TestClosedBeforeTheDeviceIsTold).
	told := func() bool { return len(rec.Named(contract.SpanIMInvoke)) > invokes }
	if err := site.Eventually(t.Context(), "RemoveFabric under way", told); err != nil {
		t.Fatal(err)
	}
	run(first.Close)
	<-ended
	site.Net().Filter(nil)

	run(func(ctx context.Context) (err error) { second, err = controller.New(ctx, cfg); return err })
	t.Cleanup(func() { run(second.Close) })
	list, inv := second.UnfinishedDecommissions(), second.Inventory()
	if len(list) != 1 || len(inv) != 1 || list[0] != inv[0].Node || !inv[0].DecommissionUnfinished || list[0].SubscriptionActive() {
		t.Fatalf("listed %v, inventory %v", list, inv)
	}
	run(func(ctx context.Context) error { return second.Registry().KeepCommissioned(ctx, list[0]) })
	if len(second.UnfinishedDecommissions()) != 0 || second.Inventory()[0].DecommissionUnfinished {
		t.Fatal("the node taken back is unfinished")
	}
	run(list[0].Start)
}
