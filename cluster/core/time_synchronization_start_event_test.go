// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// unreadableSettings is a settings store whose reads fail.
type unreadableSettings struct{ store.Settings }

func (unreadableSettings) GetSetting(context.Context, store.SettingKey) (value string, found bool, err error) {
	return "", false, errors.New("store down")
}

// tsStarted builds a server on cfg with a fake clock at now, records its
// events and attribute reports, and starts it once.
func tsStarted(t *testing.T, cfg core.TimeSynchronizationConfig, now time.Time) (*core.TimeSynchronization, *tsEvents, *[][]datatype.AttributeID) {
	t.Helper()
	cfg.Clock = clocktest.New(now)
	srv, err := core.NewTimeSynchronization(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := &tsEvents{}
	srv.SetMatterEventEmitter(rec)
	var changes [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changes = append(changes, c.Attributes) })
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })
	return srv, rec, &changes
}

func tsCount(ids []datatype.EventID, id datatype.EventID) int {
	n := 0
	for _, e := range ids {
		if e == id {
			n++
		}
	}
	return n
}

// TestTimeSyncStartReportsAnEmptyDSTList: a start with feature TZ whose
// DST list is empty after the load emits one DSTTableEmpty and no
// attribute report, as chip's Startup clears a DST list that does not load
// (TimeSynchronizationCluster.cpp:348-351 → ClearDSTOffset :826-832) —
// which chip, storing no empty list, meets at every start without DST
// offsets. Whether the node has UTC does not matter.
func TestTimeSyncStartReportsAnEmptyDSTList(t *testing.T) {
	t.Parallel()
	usAt := func(at time.Time) uint64 { return uint64(at.UnixMicro() - 946684800*1_000_000) } //nolint:gosec // after 2000
	valid, err := json.Marshal([]tsdef.DSTOffsetStruct{{Offset: 3600, ValidStarting: usAt(tsNow.Add(-time.Hour)), ValidUntil: spec.NullOf[uint64]()}})
	if err != nil {
		t.Fatal(err)
	}
	// Open-ended but not the last: validDSTOffsets refuses it, so the
	// load drops the list.
	dropped, err := json.Marshal([]tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}, {Offset: 0, ValidStarting: usAt(tsNow), ValidUntil: spec.NullOf[uint64]()}})
	if err != nil {
		t.Fatal(err)
	}
	stored := func(v string) store.Settings { return &tsSettings{m: map[string]string{"timesync.dst_offset": v}} }
	beforeUTC := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC) // before the Matter epoch: no UTC
	for _, tc := range []struct {
		name     string
		features tsdef.Feature
		store    store.Settings
		now      time.Time
		want     int
	}{
		{name: "no store", features: tsdef.FeatureTimeZone, now: tsNow, want: 1},
		{name: "nothing stored (first start)", features: tsdef.FeatureTimeZone, store: &tsSettings{}, now: tsNow, want: 1},
		{name: "an empty list stored", features: tsdef.FeatureTimeZone, store: stored("[]"), now: tsNow, want: 1},
		{name: "the store fails", features: tsdef.FeatureTimeZone, store: unreadableSettings{}, now: tsNow, want: 1},
		{name: "a stored value that does not decode", features: tsdef.FeatureTimeZone, store: stored("{"), now: tsNow, want: 1},
		{name: "a stored list the load drops", features: tsdef.FeatureTimeZone, store: stored(string(dropped)), now: tsNow, want: 1},
		{name: "no UTC", features: tsdef.FeatureTimeZone, store: &tsSettings{}, now: beforeUTC, want: 1},
		{name: "a stored list that is not empty", features: tsdef.FeatureTimeZone, store: stored(string(valid)), now: tsNow, want: 0},
		{name: "without feature TZ", features: tsdef.FeatureTimeSyncClient, store: &tsSettings{}, now: tsNow, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, rec, changes := tsStarted(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tc.features, Store: tc.store}, tc.now)
			ids, _ := rec.take()
			if got := tsCount(ids, tsdef.EventDstTableEmpty); got != tc.want {
				t.Errorf("DSTTableEmpty emitted %d times at MatterStart (events %v), want %d", got, ids, tc.want)
			}
			if tc.want == 1 && len(*changes) != 0 {
				t.Errorf("MatterStart reported %v, want no attribute report (ClearDSTOffset reports none)", *changes)
			}
		})
	}
}

// TestTimeSyncStartEventOncePerStart: a second MatterStart while the
// server runs emits nothing; a start after MatterClose is a start again
// and reports the still empty list, as chip's Startup does at each start.
func TestTimeSyncStartEventOncePerStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv, rec, _ := tsStarted(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: &tsSettings{}}, tsNow)
	if ids, _ := rec.take(); tsCount(ids, tsdef.EventDstTableEmpty) != 1 {
		t.Fatalf("first MatterStart emitted %v, want one DSTTableEmpty", ids)
	}
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, _ := rec.take(); len(ids) != 0 {
		t.Errorf("second MatterStart without MatterClose emitted %v, want nothing", ids)
	}
	if err := srv.MatterClose(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(ctx); err != nil {
		t.Fatal(err)
	}
	if ids, _ := rec.take(); tsCount(ids, tsdef.EventDstTableEmpty) != 1 {
		t.Errorf("MatterStart after MatterClose emitted %v, want one DSTTableEmpty", ids)
	}
}

// TestTimeSyncStartEventFirstOnFirstUse: a server first used by a
// command, without MatterStart, starts there — the start's
// DSTTableEmpty comes before the command's own event.
func TestTimeSyncStartEventFirstOnFirstUse(t *testing.T) {
	t.Parallel()
	srv, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone | tsdef.FeatureTimeSyncClient, Store: &tsSettings{}, Clock: clocktest.New(tsNow)})
	if err != nil {
		t.Fatal(err)
	}
	rec := &tsEvents{}
	srv.SetMatterEventEmitter(rec)
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })
	if _, err := srv.MatterInvoke(t.Context(), tsdef.CmdSetTrustedTimeSource, tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.NullOf[tsdef.FabricScopedTrustedTimeSourceStruct]()}); err != nil {
		t.Fatal(err)
	}
	ids, _ := rec.take()
	if want := []datatype.EventID{tsdef.EventDstTableEmpty, tsdef.EventMissingTrustedTimeSource}; !slices.Equal(ids, want) {
		t.Errorf("first use by SetTrustedTimeSource(null) emitted %v, want %v", ids, want)
	}
}

// TestTimeSyncStartKeepsAStoredValueThatDoesNotLoad: the start reports a stored DST value that does not
// load as an empty list but leaves it stored — chip deletes it (ClearDSTOffset
// TimeSynchronizationCluster.cpp:829); here the next start reads it as empty again and reports it
// again, which is what chip's next start does with the key gone, and SetDSTOffset replaces it.
func TestTimeSyncStartKeepsAStoredValueThatDoesNotLoad(t *testing.T) {
	t.Parallel()
	st := &tsSettings{m: map[string]string{"timesync.dst_offset": "{"}}
	_, rec, _ := tsStarted(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st}, tsNow)
	if ids, _ := rec.take(); tsCount(ids, tsdef.EventDstTableEmpty) != 1 {
		t.Fatalf("MatterStart emitted %v, want one DSTTableEmpty", ids)
	}
	if v, _, _ := st.GetSetting(context.Background(), store.Setting("timesync.dst_offset")); v != "{" {
		t.Errorf("stored DST offsets %q after MatterStart, want the stored value left as it was", v)
	}
}
