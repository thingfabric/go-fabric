// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/secure/setup"
)

// searchBound is the SearchTimeout of the tests below, well short of
// DefaultPairTimeout so the two cannot be mistaken for each other.
const searchBound = 10 * time.Second

// TestPairSearchTimeoutEndsASilentSearch (go-fabric#666): a code no
// device answers is ErrNoDevice once PairOptions.SearchTimeout has passed
// on the controller's clock, also when ctx carries a later deadline:
// without the option such a ctx alone bounds the search.
func TestPairSearchTimeoutEndsASilentSearch(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	absent, err := setup.ManualCode(dev.Discriminator()^0x0800, dev.Passcode())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	start := site.Clock().Now()
	err = site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(absent), controller.PairOptions{SearchTimeout: searchBound})
		return err
	})
	if !errors.Is(err, controller.ErrNoDevice) {
		t.Fatalf("silent search: %v, want ErrNoDevice", err)
	}
	if d := site.Clock().Now().Sub(start); d < searchBound || d > searchBound+5*time.Second {
		t.Fatalf("the search ended after %v, want SearchTimeout (%v)", d, searchBound)
	}
}

// TestPairSearchTimeoutBoundsTheSearchOnly (go-fabric#666): a device found
// within PairOptions.SearchTimeout is commissioned though the commissioning
// lasts longer than the bound — matter.js's discovery timeout no longer
// stops the device that won PASE (ParallelPaseDiscovery.ts:167-172,
// :208-209 at 2fc8945be). SearchTimeout and CommissionTimeout compose: the
// commissioning's own bound, longer than the search's, is not reached.
func TestPairSearchTimeoutBoundsTheSearchOnly(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var once sync.Once
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
			SearchTimeout:        searchBound,
			CommissionTimeout:    3 * searchBound,
			Progress: func(_ context.Context, s controller.PairingStep) {
				// After CommissioningComplete no fail-safe of the device's
				// runs out while the search's bound passes.
				if s.Number == 20 && s.Sub == 1 && s.Phase == controller.PairingSucceeded {
					once.Do(func() { <-clock.After(site.Clock(), searchBound+time.Second) })
				}
			},
		})
		return err
	}); err != nil {
		t.Fatalf("Pair past SearchTimeout: %v", err)
	}
	waited := true
	once.Do(func() { waited = false })
	if !waited {
		t.Fatal("the flow never reported CommissioningComplete: the bound did not pass during it")
	}
	if len(c.Nodes()) != 1 {
		t.Fatalf("nodes: %d, want the commissioned one", len(c.Nodes()))
	}
}
