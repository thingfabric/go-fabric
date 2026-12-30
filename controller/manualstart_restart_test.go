// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestManualStartRegistryStartConnectsStoredNodes (#729): a controller
// opened with ManualStart over a database that holds a commissioned node
// leaves the node stopped, and the registry's Start then connects it — the
// sequence Config.ManualStart documents, and matter.js's autoConnect: false
// followed by connect() (packages/matter.js/src/CommissioningController.ts:878-880,
// 726-739).
// A registry built with AutoStart off would start no node in its Start. Only
// a node stored before the start shows it: a pairing starts its node by
// itself.
func TestManualStartRegistryStartConnectsStoredNodes(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{Loopback: true, Logger: testLogger(t)})
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("ep1"), Name: "ep1"})
	if err != nil {
		t.Fatal(err)
	}
	dev := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{light}})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	var addr client.PeerAddress
	run(func(ctx context.Context) error {
		n, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		if err != nil {
			return err
		}
		addr, _ = n.PeerAddress()
		return nil
	})
	run(c.Close)

	again := site.ControllerConfig(fabrictest.ControllerOptions{})
	again.DB = cfg.DB
	again.ManualStart = true
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, again); return err })
	defer run(c.Close)
	n := c.Registry().GetByAddress(addr)
	if n == nil {
		t.Fatal("the stored node is not in the restarted controller's registry")
	}
	if err := site.Settle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := n.ConnectionState(); got != client.Disconnected {
		t.Fatalf("after New with ManualStart the node is %v, want Disconnected (not started)", got)
	}
	run(c.Registry().Start)
	wait, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if err := site.Eventually(wait, "the stored node connected after Registry().Start", func() bool {
		return n.ConnectionState() == client.Connected
	}); err != nil {
		t.Fatal(err)
	}
}
