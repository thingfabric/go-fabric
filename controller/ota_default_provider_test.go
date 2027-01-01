// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestDefaultProviderIsWrittenDaily: with AnnounceAsDefaultProvider each node
// gets the controller as its default provider, not in the first ten minutes but
// within a quarter of an hour; in a later round a node that has it is left
// alone, and one that lost it gets it again.
func TestDefaultProviderIsWrittenDaily(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	log := &lockedBuffer{}
	run := func(fn func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Run(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	advance := func(d time.Duration) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := site.Advance(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{OTA: &controller.OTAConfig{AnnounceAsDefaultProvider: true, UpdateCheck: softwareupdate.CheckOnRequestOnly()}})
	cfg.Logger = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var c *controller.Controller
	run(func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err })
	t.Cleanup(func() { run(c.Close) })
	var nodes []*client.Node
	for range 2 {
		dev := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
			cfg.OTA = &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), Applier: newRigOTAApplier(t, false, func() *node.Node { return nil })}
		}})
		run(func(ctx context.Context) error {
			n, err := c.Pair(ctx, controller.ByCode(manualCode(t, dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
			nodes = append(nodes, n)
			return err
		})
	}
	subscribed := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := site.Eventually(ctx, "the default subscriptions", func() bool { return nodes[0].SubscriptionActive() && nodes[1].SubscriptionActive() }); err != nil {
			t.Fatal(err)
		}
	}
	subscribed()
	const written = "ota.announcements.default_provider_written"
	path := client.AttributeAt(0, otareq.ClusterID, otareq.AttrDefaultOtaProviders)
	provider := func(n *client.Node) string {
		t.Helper()
		var out string
		run(func(ctx context.Context) error {
			r, err := n.Read(ctx, client.ReadRequest{Attributes: []client.AttributePath{path}, IncludeKnownVersions: true})
			if err != nil {
				return err
			}
			v, _ := r.Value(0, otareq.ClusterID, otareq.AttrDefaultOtaProviders)
			for _, e := range v.Children {
				var l otareq.ProviderLocation
				if err := l.DecodeTLV(e); err != nil {
					return err
				}
				if l.ProviderNodeId == c.Fabric().Identity.NodeID {
					out = "ours"
				}
			}
			return nil
		})
		return out
	}
	advance(9 * time.Minute)
	if n := strings.Count(log.String(), written); n != 0 {
		t.Fatalf("%d writes within 9 minutes, want none", n)
	}
	advance(7 * time.Minute)
	if n := strings.Count(log.String(), written); n != 2 || provider(nodes[0]) != "ours" || provider(nodes[1]) != "ours" {
		t.Fatalf("%d writes after 16 minutes, %q and %q; want one for each node", n, provider(nodes[0]), provider(nodes[1]))
	}
	run(func(ctx context.Context) error {
		s, err := nodes[1].Write(ctx, []client.WriteRequest{{Path: path, Value: spec.List[otareq.ProviderLocation]{}}}, client.WriteOptions{})
		if err == nil {
			err = s.Err()
		}
		return err
	})
	// Over 22 hours the site takes steps of more than twenty minutes, in which a
	// device's report and the controller's timeout for it both come due: the
	// subscriptions lapse and are made again after up to an hour, and a round
	// leaves out a node that has none when it begins. So the last hours go in
	// steps the subscriptions outlive, and each minute in which the round may
	// begin starts with both nodes subscribed.
	const earliest = 23*time.Hour + 50*time.Minute
	first := site.Fake().Monotonic()
	// Five times 4 h 24 min, each with its own limit of real time; a step is as long as
	// in one Advance over all of it, a sixtieth or up to the next deadline.
	const long = 22 * time.Hour
	for part := range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		for end := first + long*time.Duration(part+1)/5; site.Fake().Monotonic() < end; {
			step := long / 60
			if at, ok := site.Fake().Next(); ok {
				step = max(step, at.Sub(site.Fake().Now()))
			}
			if err := site.Step(ctx, min(step, end-site.Fake().Monotonic())); err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		cancel()
	}
	subscribed()
	var after time.Duration
	for strings.Count(log.String(), written) == 2 && after < 25*time.Hour {
		if after = site.Fake().Monotonic() - first; after < earliest {
			advance(min(10*time.Minute, earliest-after))
			continue
		}
		subscribed()
		advance(time.Minute)
	}
	if n := strings.Count(log.String(), written); n != 3 || after < earliest || provider(nodes[1]) != "ours" {
		t.Fatalf("%d writes %v after the first round, the second node has %q; want it written once more, in the round a day later", n, after, provider(nodes[1]))
	}
}
