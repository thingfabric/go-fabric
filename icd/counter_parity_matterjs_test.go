// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/protocol/test/icd/IcdCounterTest.ts at
// effbe2151: the boot bump, the change callback and the wrap at 2^32. The
// refused advance has no subject: a uint32 is an integer from 0 to
// 0xffffffff.
package icd_test

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/icd"
)

// bootBump derives the bump from a zero seed, as IcdCounterTest.ts:10-13 does.
func bootBump() uint32 { return icd.NewCounter(0).Value() }

func TestIcdCounter(t *testing.T) {
	t.Parallel()
	t.Run("advances the seed by a constant boot bump", func(t *testing.T) {
		t.Parallel()
		if got := icd.NewCounter(500).Value(); got != 500+bootBump() {
			t.Fatalf("value %d", got)
		}
	})
	t.Run("applies a positive boot bump", func(t *testing.T) {
		t.Parallel()
		if got := icd.NewCounter(10).Value(); got <= 10 {
			t.Fatalf("value %d", got)
		}
	})
	t.Run("emits the new value on increment", func(t *testing.T) {
		t.Parallel()
		c := icd.NewCounter(0)
		base := c.Value()
		var seen []uint32
		c.OnChange(func(v uint32) { seen = append(seen, v) })
		if got := c.Increment(); got != base+1 {
			t.Fatalf("first %d", got)
		}
		if got := c.Increment(); got != base+2 {
			t.Fatalf("second %d", got)
		}
		if !slices.Equal(seen, []uint32{base + 1, base + 2}) {
			t.Fatalf("seen %v", seen)
		}
	})
	t.Run("wraps at 2^32 (uint32 semantics)", func(t *testing.T) {
		t.Parallel()
		c := icd.NewCounter(0xffffffff - bootBump())
		if c.Value() != 0xffffffff {
			t.Fatalf("value %#x", c.Value())
		}
		if got := c.Increment(); got != 0 {
			t.Fatalf("increment %d", got)
		}
	})
	t.Run("advances by an arbitrary amount with wrap-around and emits the new value", func(t *testing.T) {
		t.Parallel()
		c := icd.NewCounter(0)
		base := c.Value()
		var seen []uint32
		c.OnChange(func(v uint32) { seen = append(seen, v) })
		if first := c.Advance(0x7fffffff); first != base+0x7fffffff {
			t.Fatalf("first %d", first)
		}
		if second := c.Advance(0xffffffff); second != base+0x7fffffff-1 {
			t.Fatalf("second %d", second)
		}
		if !slices.Equal(seen, []uint32{base + 0x7fffffff, base + 0x7fffffff - 1}) {
			t.Fatalf("seen %v", seen)
		}
	})
}

// TestRandomInitialValue holds IcdCounter.ts:46-48: 1 to 2^28.
func TestRandomInitialValue(t *testing.T) {
	t.Parallel()
	for range 64 {
		if v := icd.RandomInitialValue(); v < 1 || v > 1<<28 {
			t.Fatalf("value %#x", v)
		}
	}
}

// TestCounterReserve: a caller takes values no one else gets, across the wrap
// too, and the change callback hears nothing of it.
func TestCounterReserve(t *testing.T) {
	t.Parallel()
	c := icd.NewCounter(0xFFFFFFFF - icd.BootBump - 1) // two steps before the wrap
	c.OnChange(func(v uint32) { t.Errorf("reported %d", v) })
	if first := c.Reserve(3); first != 0xFFFFFFFF || c.Value() != 1 {
		t.Errorf("took from %#x and left %d, want 0xffffffff and 1", first, c.Value())
	}
	if first := c.Reserve(1); first != 2 {
		t.Errorf("took %d, want 2", first)
	}
}
