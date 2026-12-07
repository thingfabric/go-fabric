// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/store"
)

// dstRefusingSettings is an in-memory store.Settings that refuses the DST
// offsets' key while refuse is set.
type dstRefusingSettings struct {
	store.Settings
	mu     sync.Mutex
	m      map[string]string
	refuse bool
}

func (s *dstRefusingSettings) GetSetting(_ context.Context, key string) (value string, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok = s.m[key]
	return value, ok, nil
}

func (s *dstRefusingSettings) SetSetting(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse && key == "timesync.dst_offset" {
		return errors.New("storage full")
	}
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key] = value
	return nil
}

func (s *dstRefusingSettings) setRefuse(v bool) {
	s.mu.Lock()
	s.refuse = v
	s.mu.Unlock()
}

// TestTimeSyncRefusedDSTCutStillSettlesTheTimeZone (B6 Nachlese N4a): a
// DST offset and a time zone change at the same instant; the store refuses
// the cut DST list. The timer does not count that run as settled: it runs
// again at once, finds the DST state Active — the list is cut in memory —
// and settles the time zone with TimeZoneStatus, as chip's next LocalTime
// read would.
func TestTimeSyncRefusedDSTCutStillSettlesTheTimeZone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &dstRefusingSettings{}
	srv, rec, clk := tsServer(t, core.TimeSynchronizationConfig{Features: tsdef.FeatureTimeZone, Store: st})
	at := epochUs(tsNow) + uint64(2*time.Hour/time.Microsecond)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 0}, {Offset: 3600, ValidAt: at}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{
		{Offset: 3600, ValidStarting: epochUs(tsNow), ValidUntil: spec.ValueOf(at)},
		{Offset: 1800, ValidStarting: at, ValidUntil: spec.NullOf[uint64]()},
	}}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(0)
	_, _ = rec.take()
	st.setRefuse(true)
	clk.Advance(2 * time.Hour)
	clk.Advance(0) // the run again at once
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventTimeZoneStatus) {
		t.Errorf("events %v after the transition with the DST store refused, want TimeZoneStatus", ids)
	}
	if tz, _ := srv.MatterRead(ctx, tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 1 {
		t.Errorf("TimeZone %v after the transition, want the passed zone cut", tz)
	}
	if n := clk.Pending(); n > 1 {
		t.Errorf("%d timers armed after the settling, want at most one", n)
	}
}
