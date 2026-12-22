// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"math"
	"testing"
)

// TestBlockCounterWraps: the first block's counter is 0, and the one after
// 2^32-1 is 0 again.
func TestBlockCounterWraps(t *testing.T) {
	t.Parallel()
	var f flow
	if a, b := f.nextCounter(), f.nextCounter(); a != 0 || b != 1 || f.lastCounter() != 1 {
		t.Fatalf("counters %d, %d, last %d", a, b, f.lastCounter())
	}
	f.next = math.MaxUint32
	if a, b := f.nextCounter(), f.nextCounter(); a != math.MaxUint32 || b != 0 || f.lastCounter() != 0 {
		t.Fatalf("counters %d, %d, last %d", a, b, f.lastCounter())
	}
}
