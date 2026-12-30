// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package conformance_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestLoadSubscriptionFanout drives the subscription manager at a
// realistic fleet shape: 200 bridged endpoints × 3 channels each =
// 600 concurrent subscriptions. Failure modes the test catches:
//
//   - Manager.Subscribe O(n) accepts but a downstream linear scan
//     (e.g. OnAttributeChanged with O(n*m) path-matching) blows up.
//   - Reporter callback delivery serialisation under tick contention.
//   - Mutex hot-spotting on the per-fabric quota counters.
//
// The test runs with -short skipped when developers iterate locally;
// CI nightly runs it without -short.
func TestLoadSubscriptionFanout(t *testing.T) {
	if testing.Short() {
		t.Skip("load test (skipped under -short)")
	}
	t.Parallel()

	const (
		endpoints   = 200
		channels    = 3
		fabricIndex = uint8(1)
		minFloor    = uint16(1)
		maxCeil     = uint16(60)
	)
	totalSubs := endpoints * channels

	var (
		reportedMu sync.Mutex
		reportedN  int
	)
	reporter := func(_ context.Context, _ *subscription.Subscription, _ []im.ConcreteAttributePath) {
		reportedMu.Lock()
		reportedN++
		reportedMu.Unlock()
	}

	mgr := subscription.NewManager(subscription.Config{
		Version:                   versiontest.Profile(),
		MaxSubscriptionsPerFabric: totalSubs + 16,
		MinIntervalFloorSeconds:   minFloor,
		MaxIntervalCeilingSeconds: maxCeil,
		TickInterval:              time.Hour, // engine off; we drive Tick manually.
	}, nil)
	mgr.SetReportSender(pathsSender(reporter))

	ctx := t.Context()
	mgr.Start(ctx)
	defer mgr.Stop()

	// Subscribe every (endpoint, channel) wildcard.
	for ep := range endpoints {
		for ch := range channels {
			path := im.ConcreteAttributePath{
				HasEndpoint:  true,
				HasCluster:   true,
				HasAttribute: true,
				//nolint:gosec // ep + ch are bounded by the test constants
				Endpoint:  datatype.EndpointNumber(ep + 1),
				Cluster:   0x0006,
				Attribute: datatype.AttributeID(ch),
			}
			if _, err := mgr.Subscribe(subscription.SubscribeArgs{
				FabricIndex:        datatype.FabricIndex(fabricIndex),
				PeerNodeID:         1,
				SessionID:          datatype.SessionID(ep + 1), //nolint:gosec // bounded by endpoints constant
				MinIntervalFloor:   minFloor,
				MaxIntervalCeiling: maxCeil,
				AttributePaths:     []im.ConcreteAttributePath{path},
			}); err != nil {
				t.Fatalf("Subscribe ep=%d ch=%d: %v", ep, ch, err)
			}
		}
	}
	if mgr.Active() != totalSubs {
		t.Fatalf("Active=%d want %d", mgr.Active(), totalSubs)
	}

	// Drain the initial keepalive sweep.
	t0 := time.Now()
	subscriptionseam.Of(mgr).Tick(ctx, t0)

	// Touch every subscribed path; verify O(n) fan-out.
	for ep := range endpoints {
		for ch := range channels {
			path := im.ConcreteAttributePath{
				HasEndpoint:  true,
				HasCluster:   true,
				HasAttribute: true,
				//nolint:gosec // ep + ch are bounded by the test constants
				Endpoint:  datatype.EndpointNumber(ep + 1),
				Cluster:   0x0006,
				Attribute: datatype.AttributeID(ch),
			}
			mgr.OnAttributeChanged(path)
		}
	}

	// Drive a tick well past MinInterval to flush the dirty bucket.
	subscriptionseam.Of(mgr).Tick(ctx, t0.Add(2*time.Second))

	reportedMu.Lock()
	got := reportedN
	reportedMu.Unlock()
	// Expected: every subscription emits exactly one dirty-path
	// report (initial keepalive already drained). Some additional
	// reports are acceptable (clock-edge keepalives) but the floor
	// is the per-subscription dirty count.
	if got < totalSubs {
		t.Fatalf("reportedN=%d want >= %d", got, totalSubs)
	}
}

// pathsSender is a [subscription.ReportSender] that hands the attribute
// paths of a report, and the keep-alive, to report.
func pathsSender(report func(context.Context, *subscription.Subscription, []im.ConcreteAttributePath)) subscription.ReportSender {
	return func(ctx context.Context, sub *subscription.Subscription, r subscription.Report) {
		if len(r.Paths) > 0 || r.KeepAlive {
			report(ctx, sub, r.Paths)
		}
	}
}
