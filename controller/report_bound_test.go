// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestMaxReportBytesPerSessionReachesTheNodes: Config.MaxReportBytesPerSession
// bounds the report chunks a paired node's interactions hold: under a bound
// below one report's chunk the pairing's read of the commissioned node fails
// with interaction.ErrReportTooLarge.
func TestMaxReportBytesPerSessionReachesTheNodes(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.ManualStart = true
		cfg.MaxReportBytesPerSession = 8
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	if !errors.Is(err, interaction.ErrReportTooLarge) {
		t.Fatalf("Pair under an 8-byte report bound returned %v, want ErrReportTooLarge", err)
	}
}

// TestMaxReportBytesPerSessionBoundsTheCommissioningSteps: the commissioning
// steps' interactions over PASE and the first CASE session take the
// configured bound too, so under a bound below one report's chunk the
// pairing fails at the first commissioning read, not at the node's start
// ("Subscribe" 21.1) after it.
func TestMaxReportBytesPerSessionBoundsTheCommissioningSteps(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.ManualStart = true
		cfg.MaxReportBytesPerSession = 8
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var failed []controller.PairingStep
	err := site.Run(ctx, func(ctx context.Context) error {
		_, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{
			OnAttestationFailure: attestation.Policy{On: attestation.Accept},
			Progress: func(_ context.Context, s controller.PairingStep) {
				if s.Phase == controller.PairingFailed {
					failed = append(failed, s)
				}
			},
		})
		return err
	})
	if !errors.Is(err, interaction.ErrReportTooLarge) {
		t.Fatalf("Pair under an 8-byte report bound returned %v, want ErrReportTooLarge", err)
	}
	if len(failed) == 0 || failed[0].Name == commissioner.StepSubscribe {
		t.Fatalf("failed steps %+v, want a commissioning step before %q", failed, commissioner.StepSubscribe)
	}
}

// TestMaxReportBytesPerSessionNegativeIsRefused: a negative bound is a
// configuration error.
func TestMaxReportBytesPerSessionNegativeIsRefused(t *testing.T) {
	t.Parallel()
	cfg := config(openDB(t))
	cfg.MaxReportBytesPerSession = -1
	if c, err := controller.New(context.Background(), cfg); !errors.Is(err, controller.ErrConfiguration) {
		if err == nil {
			_ = c.Close(context.Background())
		}
		t.Fatalf("New with a negative MaxReportBytesPerSession returned %v, want ErrConfiguration", err)
	}
}

// TestMaxImageBytesPerNodeReachesTheNodes: Config.MaxImageBytesPerNode
// bounds a paired node's image: under a bound below the node's first
// read, the read's report is not applied and the image holds no
// endpoint beyond the root, which holds no cluster.
func TestMaxImageBytesPerNodeReachesTheNodes(t *testing.T) {
	t.Parallel()
	site, dev, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) {
		cfg.ManualStart = true
		cfg.MaxImageBytesPerNode = 1
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var n *client.Node
	err := site.Run(ctx, func(ctx context.Context) error {
		var err error
		n, err = c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	if err != nil {
		t.Fatalf("Pair under a 1-byte image bound: %v", err)
	}
	for _, ep := range n.Endpoints() {
		if ep.Number() != 0 || len(ep.Clusters()) != 0 {
			t.Fatalf("endpoint %d with %d clusters in an image bounded at 1 byte", ep.Number(), len(ep.Clusters()))
		}
	}
}

// TestMaxImageBytesPerNodeNegativeIsRefused: a negative bound is a
// configuration error.
func TestMaxImageBytesPerNodeNegativeIsRefused(t *testing.T) {
	t.Parallel()
	cfg := config(openDB(t))
	cfg.MaxImageBytesPerNode = -1
	if c, err := controller.New(t.Context(), cfg); !errors.Is(err, controller.ErrConfiguration) {
		if err == nil {
			_ = c.Close(t.Context())
		}
		t.Fatalf("New with a negative MaxImageBytesPerNode returned %v, want ErrConfiguration", err)
	}
}
