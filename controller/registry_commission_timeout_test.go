// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
)

// commissionThroughRegistry commissions the discovered device through
// client.Registry.Commission — the path a host takes after its own
// discovery — with CommissionTimeout set to commissionBound and progress
// as the commissioner's hook; it returns the node and the error.
func commissionThroughRegistry(t *testing.T, site *fabrictest.Site, c *controller.Controller, dev *fabrictest.Device, found client.Device, progress func(context.Context, commissioner.Step)) (*client.Node, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n *client.Node
	err := site.Run(ctx, func(ctx context.Context) (err error) {
		reg := c.Registry()
		if n, err = reg.ForDevice(ctx, found, ""); err != nil {
			t.Fatalf("ForDevice: %v", err)
		}
		return reg.Commission(ctx, n, client.CommissionOptions{
			Options: commissioner.Options{
				Passcode: dev.Passcode(), OnAttestationFailure: attestation.Policy{On: attestation.Accept}, Progress: progress,
			},
			CommissionTimeout: commissionBound,
		})
	})
	return n, err
}

// TestRegistryCommissionTimeout (go-fabric#675): CommissionOptions.
// CommissionTimeout bounds Registry.Commission as PairOptions.
// CommissionTimeout bounds Pair, though ctx has no deadline: a device
// that falls silent once PASE is established ends the commissioning with
// context.DeadlineExceeded at the bound on the controller's clock, and
// the node is not commissioned.
func TestRegistryCommissionTimeout(t *testing.T) {
	t.Parallel()
	site, dev, c, _, found := discoveredSite(t)
	n, err := commissionThroughRegistry(t, site, c, dev, found, silenceAfterPASE(site))
	checkBounded(t, err)
	if n.IsCommissioned() {
		t.Fatal("the node is commissioned after the commissioning's bound")
	}
}

// TestRegistryCommissionTimeoutPastTheCommit (go-fabric#675): a bound
// that passes once CommissioningComplete was sent no longer ends the
// commissioning (the commit cut-off, commissioner flow.go
// completeCommissioning), and the node's start that follows runs under
// ctx alone. matter.js starts the node without the commissioning's abort
// signal (CommissioningClient.ts:375 at 2fc8945be). The clock moves past
// the bound as step 98.1 starts, and Commission succeeds with the device
// commissioned.
func TestRegistryCommissionTimeoutPastTheCommit(t *testing.T) {
	t.Parallel()
	site, dev, c, _, found := discoveredSite(t)
	n, err := commissionThroughRegistry(t, site, c, dev, found, pastTheCommit(site))
	if err != nil {
		t.Fatalf("Commission with the bound passed past the commit: %v, want nil", err)
	}
	if !n.IsCommissioned() {
		t.Fatal("the node is not commissioned after a bound that passed past the commit")
	}
}

// TestPairDiscoveredCommissionTimeoutPastTheCommit (go-fabric#675): Pair
// hands its bound's rest to CommissionOptions.CommissionTimeout, so the
// bound ends at the commit cut-off on its path too.
func TestPairDiscoveredCommissionTimeoutPastTheCommit(t *testing.T) {
	t.Parallel()
	site, dev, c, _, found := discoveredSite(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n *client.Node
	err := site.Run(ctx, func(ctx context.Context) (err error) {
		n, err = c.Pair(ctx, controller.Discovered(found, dev.Passcode()), controller.PairOptions{
			OnAttestationFailure: attestation.Policy{On: attestation.Accept}, CommissionTimeout: commissionBound, Progress: pastTheCommit(site),
		})
		return err
	})
	if err != nil {
		t.Fatalf("Pair of a discovered device with the bound passed past the commit: %v, want nil", err)
	}
	if !n.IsCommissioned() {
		t.Fatal("the node is not commissioned after a bound that passed past the commit")
	}
}

// pastTheCommit is a Progress hook that moves the site's clock past
// commissionBound as step 98.1 (UpdateFabricLabel, the step after
// CommissioningComplete) starts.
func pastTheCommit(site *fabrictest.Site) func(context.Context, commissioner.Step) {
	var once sync.Once
	return func(_ context.Context, s commissioner.Step) {
		if s.Number == 98 && s.Phase == controller.PairingStarted {
			once.Do(func() { site.Fake().Advance(commissionBound) })
		}
	}
}
