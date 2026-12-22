// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sensing_test

import (
	"context"
	"sync"
	"testing"
)

// cancelAwareReading is an occupancy reading that honours its caller's
// ctx, as a per-read provider may, and hands its notifications the ctx
// the test names.
type cancelAwareReading struct {
	*occupancyReading
	mu sync.Mutex
	cb func(context.Context)
}

func (r *cancelAwareReading) MatterBoolValue(ctx context.Context) (value, observed bool) {
	if ctx.Err() != nil {
		return false, false
	}
	return r.occupancyReading.MatterBoolValue(ctx)
}

func (r *cancelAwareReading) OnMatterValueChanged(cb func(context.Context)) func() {
	r.mu.Lock()
	r.cb = cb
	r.mu.Unlock()
	return func() {}
}

// TestCancelledHostNotificationKeepsOccupancy: a host notification is a
// host call (concept v15 invariant I) — its cancellation does not reach
// Occupancy's read of the source, and a nil ctx does not panic (review
// #811 HIGH-1).
func TestCancelledHostNotificationKeepsOccupancy(t *testing.T) {
	t.Parallel()
	r := &cancelAwareReading{occupancyReading: &occupancyReading{value: true, ok: true}}
	o, _ := sourcedOccupancy(t, r)
	if err := o.MatterStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := occupancyOf(t, o); v != uint8(1) {
		t.Fatalf("Occupancy %v after start, want occupied", v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.mu.Lock()
	cb := r.cb
	r.mu.Unlock()
	cb(ctx)
	if v := occupancyOf(t, o); v != uint8(1) {
		t.Errorf("a cancelled host notification moved Occupancy to %v", v)
	}
	cb(nil) //nolint:staticcheck // a host that passes no ctx
	if v := occupancyOf(t, o); v != uint8(1) {
		t.Errorf("a nil-ctx host notification moved Occupancy to %v", v)
	}
}
