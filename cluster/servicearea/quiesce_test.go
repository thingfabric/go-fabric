// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package servicearea_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/contract"
)

// TestMatterCloseStopsTheEndTimeThrottle: the bridge's MatterClose
// disarms the EstimatedEndTime throttle's deferred report, the server's
// one timer, so nothing is reported after the server left the topology;
// the pattern of matter.js SwitchServer.ts:379-384 at effbe2151.
func TestMatterCloseStopsTheEndTimeThrottle(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_800_000_000, 0))
	cfg := vacuum(&device{})
	cfg.Clock = clk
	srv := newServer(t, cfg)
	var q contract.Lifecycle = srv
	seen := notifications(srv)
	for _, v := range []uint32{100, 200} { // from null at once, the increase held back
		if err := srv.SetEstimatedEndTime(context.Background(), &v); err != nil {
			t.Fatal(err)
		}
	}
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers armed, want the throttle's", n)
	}
	_ = q.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose, want 0", n)
	}
	clk.Advance(time.Minute)
	count := 0
	for _, id := range *seen {
		if id == sa.AttrEstimatedEndTime {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("EstimatedEndTime reported %d times, want once (the change from null)", count)
	}
}
