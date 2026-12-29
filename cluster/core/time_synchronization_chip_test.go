// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package core_test

// TimeSynchronization's features, a port of connectedhomeip at 043d5633:
// src/app/clusters/time-synchronization-server/tests/
// TestTimeSynchronizationCluster.cpp (AttributeTest TestTimeSynchronizationCluster.cpp:142-252,
// ReadAttributeTest TestTimeSynchronizationCluster.cpp:254-434, SetTrustedTimeSourceTest TestTimeSynchronizationCluster.cpp:436-489), ported
// by meaning. The server serves the optional TimeSource always, so the
// blocks with it are the ones ported. chip's fixture stubs the platform
// source (TestTimeSynchronizationCluster.cpp:67-92) so that no attempt reaches the trusted node; here the
// default platform source — the test clock, past the Matter epoch — gives
// the time, and no attempt starts either. The client itself is
// time_synchronization_client_test.go's.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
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

// tsEvents records the events with their payloads.
type tsEvents struct {
	mu     sync.Mutex
	ids    []datatype.EventID
	data   []any
	onRoot bool
}

func (r *tsEvents) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, data any, _ contract.EventPriority) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onRoot = endpoint == 0
	r.ids = append(r.ids, event)
	r.data = append(r.data, data)
}

func (r *tsEvents) take() (ids []datatype.EventID, data []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids, data = r.ids, r.data
	r.ids, r.data = nil, nil
	return ids, data
}

// tsSettings is an in-memory store.Settings.
type tsSettings struct {
	mu   sync.Mutex
	m    map[string]string
	fail bool
}

func (s *tsSettings) GetSetting(_ context.Context, key store.SettingKey) (value string, ok bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok = s.m[key.Name()]
	return value, ok, nil
}

func (s *tsSettings) SetSetting(_ context.Context, key store.SettingKey, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("storage full")
	}
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[key.Name()] = value
	return nil
}

func (s *tsSettings) CreateSetting(_ context.Context, key store.SettingKey, value string) (stored string, created bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[key.Name()]; ok {
		return v, false, nil
	}
	s.m[key.Name()] = value
	return value, true, nil
}

func (s *tsSettings) SetSettings(_ context.Context, values map[store.SettingKey]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("storage full")
	}
	if s.m == nil {
		s.m = map[string]string{}
	}
	for k, v := range values {
		s.m[k.Name()] = v
	}
	return nil
}

func (s *tsSettings) DeleteSettings(_ context.Context, keys ...store.SettingKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("storage full")
	}
	for _, k := range keys {
		delete(s.m, k.Name())
	}
	return nil
}

func (s *tsSettings) DeleteSettingsWithPrefix(_ context.Context, prefix string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("storage full")
	}
	for k := range s.m {
		if strings.HasPrefix(k, prefix) {
			delete(s.m, k)
		}
	}
	return nil
}

func (s *tsSettings) GetMetadataCounter(context.Context, string) (value uint64, ok bool, err error) {
	return 0, false, nil
}
func (s *tsSettings) SetMetadataCounter(context.Context, string, uint64) error { return nil }

// tsNow is 2026-01-01, in Matter epoch microseconds below.
var tsNow = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func tsServer(t *testing.T, cfg core.TimeSynchronizationConfig) (*core.TimeSynchronization, *tsEvents, *clocktest.Fake) {
	t.Helper()
	clk := clocktest.New(tsNow)
	cfg.Clock = clk
	srv, err := core.NewTimeSynchronization(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := &tsEvents{}
	srv.SetMatterEventEmitter(rec)
	// Started as the bridge starts a mounted server: the stored state
	// loads and the transition timer runs on clk.
	if err := srv.MatterStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })
	return srv, rec, clk
}

func tsInvoke(ctx context.Context, srv *core.TimeSynchronization, cmd datatype.CommandID, fields any) (any, error) {
	return srv.MatterInvoke(ctx, cmd, fields)
}

func tsStatus(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	var s interface{ MatterStatusCode() contract.Status }
	if errors.As(err, &s) {
		return s.MatterStatusCode()
	}
	return contract.StatusFailure
}

// TestChipTimeSyncAttributeTest ports AttributeTest: each feature adds its
// attributes to UTCTime, Granularity and TimeSource.
func TestChipTimeSyncAttributeTest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		features tsdef.Feature
		want     []datatype.AttributeID
	}{
		{0, nil},
		{tsdef.FeatureTimeSyncClient, []datatype.AttributeID{tsdef.AttrTrustedTimeSource}},
		{tsdef.FeatureNtpClient, []datatype.AttributeID{tsdef.AttrDefaultNtp, tsdef.AttrSupportsDnsResolve}},
		{tsdef.FeatureNtpServer, []datatype.AttributeID{tsdef.AttrNtpServerAvailable}},
		{tsdef.FeatureTimeZone, []datatype.AttributeID{
			tsdef.AttrTimeZone, tsdef.AttrDstOffset, tsdef.AttrLocalTime, tsdef.AttrTimeZoneDatabase,
			tsdef.AttrTimeZoneListMaxSize, tsdef.AttrDstOffsetListMaxSize,
		}},
	} {
		srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tc.features})
		var got []datatype.AttributeID
		for _, id := range srv.MatterDescribe().Attributes {
			if id < 0xF000 {
				got = append(got, id)
			}
		}
		want := append([]datatype.AttributeID{tsdef.AttrUtcTime, tsdef.AttrGranularity, tsdef.AttrTimeSource}, tc.want...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("features 0x%X: attributes %v, want %v", uint32(tc.features), got, want)
		}
	}
}

// TestChipTimeSyncReadAttributeTest ports ReadAttributeTest: every
// attribute of each selection reads, with chip's values where they are
// fixed.
func TestChipTimeSyncReadAttributeTest(t *testing.T) {
	t.Parallel()
	for _, f := range []tsdef.Feature{0, tsdef.FeatureTimeSyncClient, tsdef.FeatureNtpClient, tsdef.FeatureNtpServer, tsdef.FeatureTimeZone} {
		srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: f})
		if fm, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); fm != uint32(f) {
			t.Errorf("features 0x%X: FeatureMap %v", uint32(f), fm)
		}
		for _, id := range srv.MatterDescribe().Attributes {
			if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok {
				t.Errorf("features 0x%X: attribute 0x%04X does not read", uint32(f), id)
			}
		}
	}
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	for id, want := range map[datatype.AttributeID]any{
		tsdef.AttrTimeZoneListMaxSize:  uint8(2),
		tsdef.AttrDstOffsetListMaxSize: uint8(2),
		tsdef.AttrTimeZoneDatabase:     uint8(tsdef.TimeZoneDatabaseNone),
	} {
		if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); got != want {
			t.Errorf("attribute 0x%04X = %v, want %v", id, got, want)
		}
	}
	// InitTimeZone's one default entry; no DST offset, so LocalTime null.
	if tz, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 1 {
		t.Errorf("TimeZone %v, want the default entry", tz)
	}
	if lt, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrLocalTime); !ok || lt != nil {
		t.Errorf("LocalTime %v %v, want null", lt, ok)
	}
}

// TestChipTimeSyncSetTrustedTimeSource ports SetTrustedTimeSourceTest: a
// source is stored with the accessing fabric and emits nothing; null
// clears it and emits MissingTrustedTimeSource, one event.
func TestChipTimeSyncSetTrustedTimeSource(t *testing.T) {
	t.Parallel()
	srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeSyncClient})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})
	req := tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.ValueOf(tsdef.FabricScopedTrustedTimeSourceStruct{NodeId: 1234, Endpoint: 0})}
	if _, err := tsInvoke(ctx, srv, tsdef.CmdSetTrustedTimeSource, req); err != nil {
		t.Fatal(err)
	}
	if ids, _ := rec.take(); len(ids) != 0 {
		t.Errorf("events %v, want none", ids)
	}
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTrustedTimeSource)
	if tts, ok := v.(tsdef.TrustedTimeSourceStruct); !ok || tts.NodeId != 1234 || tts.Endpoint != 0 || tts.FabricIndex != 2 {
		t.Fatalf("TrustedTimeSource %+v", v)
	}
	if _, err := tsInvoke(ctx, srv, tsdef.CmdSetTrustedTimeSource, tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.NullOf[tsdef.FabricScopedTrustedTimeSourceStruct]()}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := rec.take(); !slices.Equal(ids, []datatype.EventID{tsdef.EventMissingTrustedTimeSource}) || !rec.onRoot {
		t.Errorf("events %v, want MissingTrustedTimeSource on the root", ids)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTrustedTimeSource); !ok || v != nil {
		t.Errorf("TrustedTimeSource %v, want null", v)
	}
}
