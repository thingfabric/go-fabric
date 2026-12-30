// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/datatype"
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

func (s *dstRefusingSettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok = s.m[key.Name()]
	return value, ok, nil
}

func (s *dstRefusingSettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse && key.Name() == "timesync.dst_offset" {
		return errors.New("storage full")
	}
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key.Name()] = value
	return nil
}

func (s *dstRefusingSettings) setRefuse(v bool) {
	s.mu.Lock()
	s.refuse = v
	s.mu.Unlock()
}

// TestTimeSyncRefusedDSTCutStillSettlesTheTimeZone: a
// DST offset and a time zone change at the same instant; the store refuses
// the cut DST list. The timer does not count that run as settled: it runs
// again at once, finds the DST state Active — the list is cut in memory —
// and settles the time zone with TimeZoneStatus, as chip's next LocalTime
// read would.
func TestTimeSyncRefusedDSTCutStillSettlesTheTimeZone(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	st := &dstRefusingSettings{}
	srv, rec, clk := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st})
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

// TestTimeSyncUsableWithoutMatterStart: a server used
// without a bridge — no MatterStart — loads the stored state on its first
// command and sets the transition timer, as contract.Lifecycle asks of a
// server used before MatterStart; a later MatterStart does not load over
// what the command set.
func TestTimeSyncUsableWithoutMatterStart(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	h := uint64(time.Hour / time.Microsecond)
	stored := `[{"offset":7200,"validAt":0,"name":"Stored"}]`
	st := &dstRefusingSettings{m: map[string]string{"timesync.time_zone": stored}}
	clk := clocktest.New(tsNow)
	srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	rec := &tsEvents{}
	srv.SetMatterEventEmitter(rec)
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })

	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidStarting: epochUs(tsNow), ValidUntil: spec.ValueOf(epochUs(tsNow) + h)}}}); err != nil {
		t.Fatal(err)
	}
	if tz, _ := srv.MatterRead(ctx, tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 1 || tz.(spec.List[tsdef.TimeZoneStruct])[0].Offset != 7200 {
		t.Errorf("TimeZone %v after the first command, want the stored zone loaded", tz)
	}
	if n := clk.Pending(); n != 1 {
		t.Fatalf("%d timers armed after SetDSTOffset without MatterStart, want the transition timer", n)
	}
	clk.Advance(0)
	_, _ = rec.take()
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if dst, _ := srv.MatterRead(ctx, tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 1 {
		t.Errorf("DSTOffset %v after MatterStart, want the command's list kept", dst)
	}
	clk.Advance(time.Hour)
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventDstTableEmpty) {
		t.Errorf("events %v after the offset ended, want DSTTableEmpty", ids)
	}
}

// TestTimeSyncDropBeforeStartRemovesTheStoredSource: the node reconciles the
// fabric state while it assembles a topology, before the bridge starts the servers
// (node/fabric_state.go, reconcileFabricState). A drop of the stored trusted time source's
// fabric before any start or command loads the store first, so the source is
// removed — in the store too, and still after a later MatterStart.
func TestTimeSyncDropBeforeStartRemovesTheStoredSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw, err := json.Marshal(tsdef.TrustedTimeSourceStruct{FabricIndex: 2, NodeId: 0x1234, Endpoint: 0})
	if err != nil {
		t.Fatal(err)
	}
	st := &dstRefusingSettings{m: map[string]string{"timesync.trusted_time_source": string(raw)}}
	srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeSyncClient, Store: st, Clock: clocktest.New(tsNow)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })
	if held := srv.MatterHeldFabrics(); !slices.Equal(held, []datatype.FabricIndex{2}) {
		t.Errorf("held %v before any start, want [2] from the store", held)
	}
	if err := srv.MatterDropFabric(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if tts, ok := srv.TrustedTimeSource(); ok {
		t.Errorf("TrustedTimeSource %+v after the drop and MatterStart, want none", tts)
	}
	if v, _, _ := st.GetSetting(ctx, store.Setting("timesync.trusted_time_source")); v != "null" {
		t.Errorf("stored source %q after the drop, want null", v)
	}
	if held := srv.MatterHeldFabrics(); len(held) != 0 {
		t.Errorf("held %v after the drop, want none", held)
	}
}
