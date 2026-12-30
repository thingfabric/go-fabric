// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster"
)

// TestAPanicOfAHeldBackReportIsContained: a held-back report runs on the
// clock; one that panics leaves the throttle to report the next change.
func TestAPanicOfAHeldBackReportIsContained(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	reports, fails := 0, false
	q := &cluster.Quieter{Clock: clk, Report: func(context.Context) {
		reports++
		if fails {
			panic("the subscriber's report")
		}
	}}
	q.Changed(t.Context(), false, false)
	fails = true
	q.Changed(t.Context(), false, false)
	clk.Advance(cluster.QuietMinimumInterval)
	fails = false
	q.Changed(t.Context(), false, false)
	clk.Advance(cluster.QuietMinimumInterval)
	if reports != 3 {
		t.Fatalf("%d reports, want 3", reports)
	}
}
