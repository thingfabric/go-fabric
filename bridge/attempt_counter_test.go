// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestAttemptCounterEngagesOncePerBudget: attempts that fail at the same time
// are each counted once, and one of each [paseMaxErrors] engages the lockout.
func TestAttemptCounterEngagesOncePerBudget(t *testing.T) {
	t.Parallel()
	const budgets = 3
	var c attemptCounter
	var engaged, counted atomic.Int32
	var wg sync.WaitGroup
	for range budgets * paseMaxErrors {
		wg.Go(func() {
			got := c.fail(nil, time.UnixMilli(1))
			counted.Add(int32(got.n)) //nolint:gosec // at most paseMaxErrors
			if (got.cooldown != 0) != (got.n == paseMaxErrors) {
				t.Errorf("attempt %d engaged a lockout of %v", got.n, got.cooldown)
			}
			if got.cooldown != 0 {
				engaged.Add(1)
			}
		})
	}
	wg.Wait()
	if want := int32(budgets * paseMaxErrors * (paseMaxErrors + 1) / 2); engaged.Load() != budgets || counted.Load() != want {
		t.Errorf("%d lockouts, numbers add up to %d; want %d, %d", engaged.Load(), counted.Load(), budgets, want)
	}
}
