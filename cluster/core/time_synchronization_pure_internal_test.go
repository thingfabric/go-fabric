// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"fmt"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
)

// TestLocalTimeReadAnswersWhatSettlingLeaves (decision A37): the LocalTime
// read computed from memory (localTimeAtLocked) answers, at every instant
// around the transitions of each list, what the same read answers once
// settleLocked — chip's read-time bookkeeping — has run, and a second
// settling changes nothing more.
func TestLocalTimeReadAnswersWhatSettlingLeaves(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := uint64(start.UnixMicro() - matterEpochOffsetSec*1_000_000) //nolint:gosec // after 2000
	h := uint64(time.Hour / time.Microsecond)
	until := func(at uint64) spec.Nullable[uint64] { return spec.ValueOf(at) }
	never := spec.NullOf[uint64]()
	zones := map[string][]tsdef.TimeZoneStruct{
		"one":      {{Offset: 3600}},
		"two":      {{Offset: 3600}, {Offset: 7200, ValidAt: base + 2*h}},
		"two-past": {{Offset: 3600}, {Offset: -3600, ValidAt: base - h}},
	}
	offsets := map[string][]tsdef.DSTOffsetStruct{
		"none":            nil,
		"open":            {{Offset: 3600, ValidUntil: never}},
		"ends":            {{Offset: 3600, ValidUntil: until(base + h)}},
		"ends-then-next":  {{Offset: 3600, ValidUntil: until(base + h)}, {Offset: 1800, ValidStarting: base + 3*h, ValidUntil: never}},
		"zero-then-next":  {{Offset: 0, ValidUntil: until(base + h)}, {Offset: 0, ValidStarting: base + 2*h, ValidUntil: never}},
		"future":          {{Offset: 3600, ValidStarting: base + 2*h, ValidUntil: until(base + 4*h)}},
		"adjacent-chains": {{Offset: 3600, ValidUntil: until(base + h)}, {Offset: 7200, ValidStarting: base + h, ValidUntil: until(base + 2*h)}},
	}
	for zn, tz := range zones {
		for dn, dst := range offsets {
			for step := uint64(0); step <= 10; step++ {
				name := fmt.Sprintf("%s/%s/+%dm", zn, dn, step*30)
				clk := clocktest.New(start.Add(time.Duration(step) * 30 * time.Minute)) //nolint:gosec // small
				srv := &TimeSynchronization{}
				srv.SetClock(clk)
				srv.state.timeZone = append([]tsdef.TimeZoneStruct(nil), tz...)
				srv.state.dstOffset = append([]tsdef.DSTOffsetStruct(nil), dst...)
				srv.mu.Lock()
				before, beforeOK := srv.localTimeAtLocked()
				var p pending
				srv.settleLocked(context.Background(), &p)
				after, afterOK := srv.localTimeAtLocked()
				var again pending
				srv.settleLocked(context.Background(), &again)
				srv.mu.Unlock()
				if before != after || beforeOK != afterOK {
					t.Errorf("%s: the read answers %d (%v) before settling, %d (%v) after", name, before, beforeOK, after, afterOK)
				}
				if len(again.events) != 0 || len(again.attrs) != 0 {
					t.Errorf("%s: a second settling emitted %d events, %d changes", name, len(again.events), len(again.attrs))
				}
			}
		}
	}
}
