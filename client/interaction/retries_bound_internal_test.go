// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"math"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// TestSustainRetries_NeverShrinkBelowTheFirstInterval: a sustained
// subscription's schedule built from out-of-range fields never yields an
// interval of 0 s or less nor one below its first (a hardening beyond
// matter.js).
func TestSustainRetries_NeverShrinkBelowTheFirstInterval(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]clock.RetrySchedule{
		"backoff 0.5": {InitialInterval: 15 * time.Second, BackoffFactor: 0.5},
		"backoff NaN": {InitialInterval: 15 * time.Second, BackoffFactor: math.NaN()},
		"initial -1s": {InitialInterval: -time.Second, BackoffFactor: 2},
		"maximum -1s": {InitialInterval: 15 * time.Second, BackoffFactor: 2, MaximumInterval: -time.Second},
		"jitter -3":   {InitialInterval: 15 * time.Second, BackoffFactor: 2, JitterFactor: -3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := sustainRetries(cfg).Intervals(func() float64 { return 0.5 })
			first, _ := r.Next()
			if first <= 0 {
				t.Fatalf("first interval %v, want a positive one", first)
			}
			for i := range 1000 {
				if iv, _ := r.Next(); iv < first || iv <= 0 {
					t.Fatalf("step %d: interval %v, want at least %v", i, iv, first)
				}
			}
		})
	}
}
