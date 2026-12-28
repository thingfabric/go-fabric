// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package clock_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
)

// TestMatterTimeOf holds MatterTimeOf to the epoch-s rule: seconds since
// 2000-01-01 UTC, false before the epoch and past 32 bits; it follows
// the clock it reads.
func TestMatterTimeOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at   time.Time
		want uint32
		ok   bool
	}{
		{time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), 0, true},
		{time.Date(2023, 11, 14, 22, 13, 20, 0, time.UTC), 1700000000 - 946684800, true},
		{time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC), 0, false},
		{time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), 0, false},
	} {
		got, ok := clock.MatterTimeOf(clocktest.New(tc.at))()
		if got != tc.want || ok != tc.ok {
			t.Errorf("%v: got %d, %v; want %d, %v", tc.at, got, ok, tc.want, tc.ok)
		}
	}
	fake := clocktest.New(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	mt := clock.MatterTimeOf(fake)
	fake.Advance(90 * time.Second)
	if got, ok := mt(); !ok || got != 90 {
		t.Errorf("after 90 s: %d, %v", got, ok)
	}
	if _, ok := clock.MatterTimeOf(nil)(); !ok {
		t.Error("the system clock reads no Matter time")
	}
}

// TestMatterMicros: microseconds since the Matter epoch, none before it.
func TestMatterMicros(t *testing.T) {
	t.Parallel()
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for at, want := range map[time.Time]uint64{epoch: 0, epoch.Add(90*time.Second + time.Microsecond): 90_000_001} {
		if got, ok := clock.MatterMicros(at); !ok || got != want {
			t.Errorf("%v: %d %v, want %d", at, got, ok, want)
		}
	}
	if got, ok := clock.MatterMicros(epoch.Add(-time.Microsecond)); ok || got != 0 {
		t.Errorf("before the epoch: %d %v", got, ok)
	}
}
