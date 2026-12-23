// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"testing"
	"time"
)

// TestDefaultSubscriptionKeepsItsOwnIntervals (review II, R2-P6-api-2356):
// the node keeps a copy of the interval bounds it is given and hands out a
// copy, so neither a write to the caller's options nor one to the returned
// changes the node's setting.
func TestDefaultSubscriptionKeepsItsOwnIntervals(t *testing.T) {
	t.Parallel()
	n, _, _ := testNode(t, &MemoryStore{})
	given := SubscribeOptions{MinIntervalFloor: Interval(2 * time.Second), MaxIntervalCeiling: Interval(time.Minute)}
	mine := given
	if err := n.SetDefaultSubscription(t.Context(), &mine); err != nil {
		t.Fatal(err)
	}
	mine.MinIntervalFloor, mine.MaxIntervalCeiling = Interval(7*time.Second), Interval(time.Hour)
	got := n.DefaultSubscription()
	if got.MinIntervalFloor != given.MinIntervalFloor || got.MaxIntervalCeiling != given.MaxIntervalCeiling {
		t.Fatalf("after the caller's write: %+v, want %+v", got, given)
	}
	got.MinIntervalFloor, got.MaxIntervalCeiling = Interval(9*time.Second), Interval(2*time.Hour)
	if again := n.DefaultSubscription(); again.MinIntervalFloor != given.MinIntervalFloor || again.MaxIntervalCeiling != given.MaxIntervalCeiling {
		t.Fatalf("after a write to the returned options: %+v, want %+v", again, given)
	}
}
