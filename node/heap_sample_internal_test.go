// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"runtime"
	"testing"
	"time"
)

// TestHeapReadOncePerSample (review II, R2-P6-bound-2453): the heap
// attributes read within heapSampleAge of each other share one
// runtime.ReadMemStats, which stops the world; a read after it reads
// again.
func TestHeapReadOncePerSample(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	reads := 0
	h := &runtimeHeap{
		readMemStats: func(m *runtime.MemStats) { reads++; m.HeapAlloc = uint64(reads) },
		now:          func() time.Time { return now },
	}
	h.CurrentHeapFree(context.Background())
	used, _ := h.CurrentHeapUsed(context.Background())
	if reads != 1 || used != 1 {
		t.Fatalf("two reads within the sample: %d heap readings (used %d), want 1", reads, used)
	}
	now = now.Add(heapSampleAge)
	if used, _ := h.CurrentHeapUsed(context.Background()); reads != 2 || used != 2 {
		t.Errorf("a read after the sample: %d heap readings (used %d), want 2", reads, used)
	}
}

// TestHeapWatermark ([Config].HeapWatermarks): the watermark is the
// highest HeapAlloc of the readings, never below the CurrentHeapUsed the
// same reading serves; ResetWatermarks restarts it at the current reading,
// so after it the watermark is at least the use and at most the
// watermark before (TC-DGSW-2.3's checks).
func TestHeapWatermark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	allocs := []uint64{100, 300, 200, 150}
	reads := 0
	h := &runtimeHeap{
		readMemStats: func(m *runtime.MemStats) { m.HeapAlloc = allocs[min(reads, len(allocs)-1)]; reads++ },
		now:          func() time.Time { return now },
	}
	step := func() { now = now.Add(heapSampleAge) }
	check := func(name string, wantUsed, wantMark uint64) {
		t.Helper()
		used, _ := h.CurrentHeapUsed(ctx)
		mark, _ := h.CurrentHeapHighWatermark(ctx)
		if used != wantUsed || mark != wantMark || mark < used {
			t.Errorf("%s: used %d watermark %d, want %d and %d", name, used, mark, wantUsed, wantMark)
		}
	}
	check("first reading", 100, 100)
	step()
	check("a higher reading", 300, 300)
	step()
	check("a lower reading", 200, 300)
	if err := h.ResetWatermarks(ctx); err != nil {
		t.Fatal(err)
	}
	check("reset within the sample", 200, 200)
	step()
	check("a lower reading after the reset", 150, 200)
	if reads != 4 {
		t.Errorf("%d heap readings, want 4 (one per sample)", reads)
	}
}
