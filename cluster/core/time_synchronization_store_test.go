// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// TestTimeSyncRefusedStoreKeepsTheValue: a store that refuses leaves
// DefaultNTP and DSTOffset as they were, reports no change and emits no
// DSTStatus; DefaultNTP answers FAILURE and SetDSTOffset CONSTRAINT_ERROR
// (chip's statuses, TimeSynchronizationCluster.cpp:1271-1273, :1228-1238
// at 043d5633).
func TestTimeSyncRefusedStoreKeepsTheValue(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tzAll, Store: &tsSettings{fail: true}})
	var changed []datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) { changed = append(changed, c.Attributes...) })
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDefaultNtp, tsdef.SetDefaultNtpRequest{DefaultNtp: spec.ValueOf("fd00::1")}); tsStatus(err) != contract.StatusFailure {
		t.Errorf("SetDefaultNTP: %v, want FAILURE", err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDefaultNtp); v != nil {
		t.Errorf("DefaultNTP %v served after the refused store, want null", v)
	}
	h := uint64(time.Hour / time.Microsecond)
	list := []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.ValueOf(epochUs(tsNow) + h)}}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: list}); tsStatus(err) != contract.StatusConstraintError {
		t.Errorf("SetDSTOffset: %v, want CONSTRAINT_ERROR", err)
	}
	if dst, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 0 {
		t.Errorf("DSTOffset %v served after the refused store", dst)
	}
	if slices.Contains(changed, tsdef.AttrDefaultNtp) || slices.Contains(changed, tsdef.AttrDstOffset) {
		t.Errorf("changes reported %v", changed)
	}
	if ids, _ := rec.take(); slices.Contains(ids, tsdef.EventDstStatus) {
		t.Errorf("events %v after the refused store", ids)
	}
}

// readFailingSettings is a settings store whose reads fail.
type readFailingSettings struct{ tsSettings }

func (*readFailingSettings) GetSetting(context.Context, store.SettingKey) (value string, ok bool, err error) {
	return "", false, errors.New("the store cannot read")
}

// TestTimeSyncLoadIsHeldToTheRules: stored TimeZone and DSTOffset lists
// are held to the setters' capacity and rules when they load, and a read
// error is logged, not taken for "none stored" in silence.
func TestTimeSyncLoadIsHeldToTheRules(t *testing.T) {
	t.Parallel()
	later := epochUs(tsNow) + uint64(time.Hour/time.Microsecond)
	st := &tsSettings{m: map[string]string{
		"timesync.time_zone":  fmt.Sprintf(`[{"Offset":3600,"ValidAt":0},{"Offset":7200,"ValidAt":%d},{"Offset":0,"ValidAt":%d}]`, later, later+1),
		"timesync.dst_offset": `[{"Offset":3600,"ValidStarting":200,"ValidUntil":{"Value":100}}]`,
	}}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st, Logger: logger})
	if tz, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 2 {
		t.Errorf("TimeZone %v, want the first two stored entries", tz)
	}
	if dst, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 0 {
		t.Errorf("DSTOffset %v, want the invalid stored list dropped", dst)
	}
	if !strings.Contains(logs.String(), "TimeZone") || !strings.Contains(logs.String(), "DSTOffset") {
		t.Errorf("log %q, want the cut TimeZone and the dropped DSTOffset", logs.String())
	}

	logs.Reset()
	tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: &readFailingSettings{}, Logger: logger})
	if !strings.Contains(logs.String(), "the store cannot read") {
		t.Errorf("log %q, want the read error", logs.String())
	}
}

// TestTimeSyncRefusedTimeZoneTouchesNothing: a SetTimeZone whose list is
// malformed changes neither the served list nor the stored one, also when a
// time zone of the held list has started meanwhile.
func TestTimeSyncRefusedTimeZoneTouchesNothing(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	st := &tsSettings{}
	srv, _, clk := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone, Store: st})
	later := epochUs(tsNow) + uint64(time.Hour/time.Microsecond)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600}, {Offset: 7200, ValidAt: later}}}); err != nil {
		t.Fatal(err)
	}
	stored := st.m["timesync.time_zone"]
	// The wall clock passes the second zone's start; the timer has not fired.
	clk.StepWall(2 * time.Hour)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 0, ValidAt: 1}}}); tsStatus(err) != contract.StatusConstraintError {
		t.Fatalf("a first zone valid at 1: %v, want CONSTRAINT_ERROR", err)
	}
	if tz, _ := srv.MatterRead(ctx, tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 2 {
		t.Errorf("TimeZone %v after the refused list, want the two entries", tz)
	}
	if got := st.m["timesync.time_zone"]; got != stored {
		t.Errorf("stored %s after the refused list, want %s", got, stored)
	}
}

// TestTimeSyncClearedDefaultNTPStaysNull: a DefaultNTP cleared to null reads
// null after a restart, and the time client asks no NTP server.
func TestTimeSyncClearedDefaultNTPStaysNull(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	st := &tsSettings{}
	cfg := core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureNtpClient, Store: st, PlatformTime: noPlatformTime}
	srv, _, _ := tsServer(t, cfg)
	for _, req := range []tsdef.SetDefaultNtpRequest{{DefaultNtp: spec.ValueOf("fd00::1")}, {DefaultNtp: spec.NullOf[string]()}} {
		if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDefaultNtp, req); err != nil {
			t.Fatal(err)
		}
	}
	ntp := &fakeNTP{at: tsNow}
	cfg.NTPClient = ntp
	again, sig, _ := tsClient(t, cfg, "")
	if v, _ := again.MatterRead(ctx, tsdef.AttrDefaultNtp); v != nil {
		t.Errorf("DefaultNTP %q after the restart, want null", v)
	}
	if name, ok := again.DefaultNTP(); ok {
		t.Errorf("DefaultNTP() = %q, true after the restart, want none", name)
	}
	again.Start(context.Background())
	sig.wait(t, "TimeFailure")
	if ev, _ := sig.seen(); !slices.Equal(ev, []datatype.EventID{tsdef.EventTimeFailure}) {
		t.Errorf("events %v, want TimeFailure", ev)
	}
	_ = again.Stop(t.Context())
	if len(ntp.servers) != 0 {
		t.Errorf("NTP servers asked: %q, want none", ntp.servers)
	}
}

// TestTimeSyncEmptyDefaultNTPNamesNoServer: an empty DefaultNTP, which
// SetDefaultNTP accepts, is no server to ask.
func TestTimeSyncEmptyDefaultNTPNamesNoServer(t *testing.T) {
	t.Parallel()
	ntp := &fakeNTP{at: tsNow}
	srv, sig, _ := tsClient(t, core.TimeSynchronizationConfig{
		Version: versiontest.Profile(), Features: tsdef.FeatureNtpClient, PlatformTime: noPlatformTime, NTPClient: ntp,
		Store: &tsSettings{m: map[string]string{"timesync.default_ntp": `""`}},
	}, "")
	srv.Start(context.Background())
	sig.wait(t, "TimeFailure")
	_ = srv.Stop(t.Context())
	if ev, _ := sig.seen(); !slices.Equal(ev, []datatype.EventID{tsdef.EventTimeFailure}) || len(ntp.servers) != 0 {
		t.Errorf("events %v, NTP servers asked %q; want TimeFailure and none", ev, ntp.servers)
	}
}
