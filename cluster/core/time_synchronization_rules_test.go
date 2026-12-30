// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core_test

// The rules of the TimeSynchronization features beyond chip's unit tests,
// read from TimeSynchronizationCluster.cpp at 043d5633: the four command
// handlers' statuses and events (:1141-1278), the list rules
// (:621-818), LocalTime (:877-1010), the fabric removal (:1023-1031), the
// command lists (:1069-1110) and the stored state (:333-353).

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

const tzAll = tsdef.FeatureTimeZone | tsdef.FeatureNtpClient | tsdef.FeatureNtpServer | tsdef.FeatureTimeSyncClient

// epochUs is t in Matter epoch microseconds.
func epochUs(at time.Time) uint64 { return uint64(at.UnixMicro() - 946684800*1_000_000) } //nolint:gosec // after 2000

func name(s string) *string { return &s }

func TestTimeSyncCommandLists(t *testing.T) {
	t.Parallel()
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile()})
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{tsdef.CmdSetUtcTime}) {
		t.Errorf("accepted %v without features", got)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{}); tsStatus(err) != contract.StatusUnsupportedCommand {
		t.Errorf("SetTimeZone without TZ: %v, want UnsupportedCommand", err)
	}
	all, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tzAll})
	got := all.MatterDescribe().AcceptedCommands
	slices.Sort(got)
	if want := []datatype.CommandID{tsdef.CmdSetUtcTime, tsdef.CmdSetTrustedTimeSource, tsdef.CmdSetTimeZone, tsdef.CmdSetDstOffset, tsdef.CmdSetDefaultNtp}; !slices.Equal(got, want) {
		t.Errorf("accepted %v, want %v", got, want)
	}
	if got := all.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{tsdef.CmdSetTimeZoneResponse}) {
		t.Errorf("generated %v", got)
	}
	ev := all.MatterDescribe().Events
	slices.Sort(ev)
	if want := []datatype.EventID{0, 1, 2, 3, 4}; !slices.Equal(ev, want) {
		t.Errorf("events %v, want %v", ev, want)
	}
}

func TestTimeSyncSetTimeZoneRules(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	at := epochUs(tsNow.Add(time.Hour))
	for label, tc := range map[string]struct {
		list []tsdef.TimeZoneStruct
		want contract.Status
	}{
		"three entries":         {[]tsdef.TimeZoneStruct{{}, {ValidAt: at}, {ValidAt: at + 1}}, contract.StatusResourceExhausted},
		"offset below":          {[]tsdef.TimeZoneStruct{{Offset: -43201}}, contract.StatusConstraintError},
		"offset above":          {[]tsdef.TimeZoneStruct{{Offset: 50401}}, contract.StatusConstraintError},
		"first valid later":     {[]tsdef.TimeZoneStruct{{ValidAt: at}}, contract.StatusConstraintError},
		"second valid at 0":     {[]tsdef.TimeZoneStruct{{}, {}}, contract.StatusConstraintError},
		"name of 65 bytes":      {[]tsdef.TimeZoneStruct{{Name: name(strings.Repeat("x", 65))}}, contract.StatusConstraintError},
		"one entry":             {[]tsdef.TimeZoneStruct{{Offset: 3600, Name: name("Europe/Berlin")}}, contract.StatusSuccess},
		"two entries":           {[]tsdef.TimeZoneStruct{{Offset: 3600}, {Offset: 7200, ValidAt: at}}, contract.StatusSuccess},
		"bounds and name of 64": {[]tsdef.TimeZoneStruct{{Offset: -43200, Name: name(strings.Repeat("x", 64))}, {Offset: 50400, ValidAt: at}}, contract.StatusSuccess},
	} {
		srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
		resp, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: tc.list})
		if got := tsStatus(err); got != tc.want {
			t.Errorf("%s: %v, want %v", label, err, tc.want)
			continue
		}
		tz, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone)
		list := tz.(spec.List[tsdef.TimeZoneStruct])
		if tc.want != contract.StatusSuccess {
			if len(list) != 1 || list[0].Offset != 0 {
				t.Errorf("%s: a refused list changed TimeZone to %+v", label, list)
			}
			continue
		}
		if len(list) != len(tc.list) || list[0].Offset != tc.list[0].Offset {
			t.Errorf("%s: TimeZone %+v", label, list)
		}
		if r, ok := resp.(tsdef.SetTimeZoneResponse); !ok || !r.DstOffsetRequired {
			t.Errorf("%s: response %+v, want DSTOffsetRequired", label, resp)
		}
		// The DST list is cleared for the new zone (TimeSynchronizationCluster.cpp:1206-1211).
		if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventDstTableEmpty) {
			t.Errorf("%s: events %v, want DSTTableEmpty", label, ids)
		}
	}
}

// A SetTimeZone list of three entries reaches the server off the wire: the
// decoder holds the list to its type only (the relaxation, script/clustergen
// relaxed.go), so the server's RESOURCE_EXHAUSTED answers it, as chip's
// HandleSetTimeZone does (TimeSynchronizationCluster.cpp:621-634,
// :1164-1179 at 043d5633), which TC-TIMESYNC-2.4 step 16 expects.
func TestTimeSyncSetTimeZoneThreeEntriesDecode(t *testing.T) {
	t.Parallel()
	at := epochUs(tsNow.Add(time.Hour))
	fields := decodeSetTimeZone(t, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{}, {ValidAt: at}, {ValidAt: at + 1}}})
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, fields); tsStatus(err) != contract.StatusResourceExhausted {
		t.Errorf("three entries: %v, want RESOURCE_EXHAUSTED", err)
	}
}

// An empty SetTimeZone list reaches the server off the wire too (the
// relaxation removes the lower bound with the upper) and clears the time
// zone to the default entry, as chip's SetTimeZone does
// (TimeSynchronizationCluster.cpp:632-634 at 043d5633).
func TestTimeSyncSetTimeZoneEmptyDecodeClears(t *testing.T) {
	t.Parallel()
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("A")}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, decodeSetTimeZone(t, tsdef.SetTimeZoneRequest{})); err != nil {
		t.Fatalf("empty list: %v", err)
	}
	tz, _ := srv.MatterRead(ctx, tsdef.AttrTimeZone)
	if l := tz.(spec.List[tsdef.TimeZoneStruct]); len(l) != 1 || l[0].Offset != 0 || l[0].Name != nil {
		t.Errorf("TimeZone %v after an empty list, want the default entry", tz)
	}
}

// decodeSetTimeZone encodes req and decodes it as the IM layer does, so
// the server receives what the wire carries past the generated decoder.
func decodeSetTimeZone(t *testing.T, req tsdef.SetTimeZoneRequest) any {
	t.Helper()
	enc := tlv.NewEncoder()
	req.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	dec := tlv.NewDecoder(raw)
	open, err := dec.Next()
	if err != nil {
		t.Fatal(err)
	}
	n, err := spec.ReadContainer(dec, open)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := tsdef.Definition(versiontest.Profile()).Command(tsdef.CmdSetTimeZone, spec.Request).Decode(n)
	if err != nil {
		t.Fatalf("SetTimeZone %d entries refused by the decoder: %v", len(req.TimeZone), err)
	}
	return fields
}

// A changed active offset emits TimeZoneStatus
// (TimeSynchronizationCluster.cpp:710-726 sets the flag, :1183-1187 emits); an
// empty list restores the default entry.
func TestTimeSyncTimeZoneStatusAndDefault(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("A")}}}); err != nil {
		t.Fatal(err)
	}
	ids, data := rec.take()
	i := slices.Index(ids, tsdef.EventTimeZoneStatus)
	if i < 0 || data[i].(tsdef.TimeZoneStatusEvent).Offset != 3600 || *data[i].(tsdef.TimeZoneStatusEvent).Name != "A" {
		t.Fatalf("events %v %v, want TimeZoneStatus 3600 A", ids, data)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("A")}}}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := rec.take(); slices.Contains(ids, tsdef.EventTimeZoneStatus) {
		t.Errorf("the same zone emitted TimeZoneStatus: %v", ids)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{}); err != nil {
		t.Fatal(err)
	}
	if tz, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 1 || tz.(spec.List[tsdef.TimeZoneStruct])[0].Offset != 0 {
		t.Errorf("TimeZone %v after an empty list, want the default entry", tz)
	}
}

// With a database that knows the zone, SetTimeZone takes its DST offsets
// and answers DSTOffsetRequired false with DSTStatus(true)
// (SetTimeZoneResponse, TimeSynchronizationCluster.cpp:1192-1202).
func TestTimeSyncTimeZoneDatabase(t *testing.T) {
	t.Parallel()
	full := tsdef.TimeZoneDatabaseFull
	offsets := []tsdef.DSTOffsetStruct{{Offset: 3600, ValidStarting: 0, ValidUntil: spec.NullOf[uint64]()}}
	srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{
		Version:  versiontest.Profile(),
		Features: tsdef.FeatureTimeZone, TimeZoneDatabase: &full,
		DSTOffsetsFor: func(_ context.Context, n string) ([]tsdef.DSTOffsetStruct, bool) {
			return offsets, n == "Europe/Berlin"
		},
	})
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("Europe/Berlin")}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.(tsdef.SetTimeZoneResponse).DstOffsetRequired {
		t.Error("DSTOffsetRequired with a database that knows the zone")
	}
	ids, data := rec.take()
	if i := slices.Index(ids, tsdef.EventDstStatus); i < 0 || !data[i].(tsdef.DstStatusEvent).DstOffsetActive {
		t.Errorf("events %v, want DSTStatus(true)", ids)
	}
	if lt, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrLocalTime); lt != epochUs(tsNow)+7200*1_000_000 {
		t.Errorf("LocalTime %v, want UTC + 2 h", lt)
	}
}

func TestTimeSyncSetDSTOffsetRules(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	now := epochUs(tsNow)
	h := uint64(time.Hour / time.Microsecond)
	for label, tc := range map[string]struct {
		list []tsdef.DSTOffsetStruct
		want contract.Status
	}{
		"three":                 {[]tsdef.DSTOffsetStruct{{ValidUntil: spec.ValueOf(h)}, {ValidStarting: h, ValidUntil: spec.ValueOf(2 * h)}, {ValidStarting: 2 * h, ValidUntil: spec.NullOf[uint64]()}}, contract.StatusResourceExhausted},
		"ends before it starts": {[]tsdef.DSTOffsetStruct{{ValidStarting: 2 * h, ValidUntil: spec.ValueOf(h)}}, contract.StatusConstraintError},
		"overlap":               {[]tsdef.DSTOffsetStruct{{ValidUntil: spec.ValueOf(2 * h)}, {ValidStarting: h, ValidUntil: spec.NullOf[uint64]()}}, contract.StatusConstraintError},
		"open-ended first":      {[]tsdef.DSTOffsetStruct{{ValidUntil: spec.NullOf[uint64]()}, {ValidStarting: h, ValidUntil: spec.NullOf[uint64]()}}, contract.StatusConstraintError},
		"valid":                 {[]tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.ValueOf(now + h)}, {ValidStarting: now + h, ValidUntil: spec.NullOf[uint64]()}}, contract.StatusSuccess},
	} {
		srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
		_, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: tc.list})
		if got := tsStatus(err); got != tc.want {
			t.Errorf("%s: %v, want %v", label, err, tc.want)
			continue
		}
		dst, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDstOffset)
		if tc.want != contract.StatusSuccess {
			if len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 0 {
				t.Errorf("%s: a refused list was stored", label)
			}
			continue
		}
		// From no list (Invalid) to an active offset: DSTStatus(true).
		ids, data := rec.take()
		if i := slices.Index(ids, tsdef.EventDstStatus); i < 0 || !data[i].(tsdef.DstStatusEvent).DstOffsetActive {
			t.Errorf("%s: events %v, want DSTStatus(true)", label, ids)
		}
	}
}

// LocalTime adds the zone's offset and the DST offset in effect; the last
// DST offset expiring empties the list (DSTTableEmpty) and LocalTime turns
// null (UpdateDSTOffsetState, TimeSynchronizationCluster.cpp:954-1010).
func TestTimeSyncLocalTime(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	srv, rec, clk := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeZone})
	now := epochUs(tsNow)
	h := uint64(time.Hour / time.Microsecond)
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.ValueOf(now + h)}}}); err != nil {
		t.Fatal(err)
	}
	_, _ = rec.take()
	if lt, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrLocalTime); lt != now+2*h {
		t.Fatalf("LocalTime %v, want UTC + 2 h", lt)
	}
	clk.Advance(2 * time.Hour)
	if lt, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrLocalTime); !ok || lt != nil {
		t.Errorf("LocalTime %v after the last DST offset ended, want null", lt)
	}
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventDstTableEmpty) {
		t.Errorf("events %v, want DSTTableEmpty", ids)
	}
	// A second zone becomes the active one once its time has come.
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600}, {Offset: 7200, ValidAt: epochUs(clk.Now()) + h}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{ValidUntil: spec.NullOf[uint64](), Offset: 0}}}); err != nil {
		t.Fatal(err)
	}
	_, _ = rec.take()
	clk.Advance(2 * time.Hour)
	if lt, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrLocalTime); lt != epochUs(clk.Now())+2*h {
		t.Errorf("LocalTime %v, want UTC + 2 h under the second zone", lt)
	}
	if ids, _ := rec.take(); !slices.Contains(ids, tsdef.EventTimeZoneStatus) {
		t.Errorf("events %v, want TimeZoneStatus", ids)
	}
	if tz, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone); len(tz.(spec.List[tsdef.TimeZoneStruct])) != 1 {
		t.Errorf("TimeZone %v, want the passed zone dropped", tz)
	}
}

func TestTimeSyncSetDefaultNTPRules(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for label, tc := range map[string]struct {
		dns  bool
		ntp  spec.Nullable[string]
		want contract.Status
	}{
		"ipv6":              {false, spec.ValueOf("fd00::1"), contract.StatusSuccess},
		"ipv4, no dns":      {false, spec.ValueOf("192.168.1.1"), contract.StatusInvalidCommand},
		"domain, no dns":    {false, spec.ValueOf("pool.ntp.org"), contract.StatusInvalidCommand},
		"domain, dns":       {true, spec.ValueOf("pool.ntp.org"), contract.StatusSuccess},
		"no dot":            {true, spec.ValueOf("ntp"), contract.StatusInvalidCommand},
		"too long":          {true, spec.ValueOf(strings.Repeat("a", 125) + ".org"), contract.StatusConstraintError},
		"null":              {false, spec.NullOf[string](), contract.StatusSuccess},
		"empty is accepted": {false, spec.ValueOf(""), contract.StatusSuccess},
	} {
		srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureNtpClient, SupportsDNSResolve: tc.dns})
		_, err := srv.MatterInvoke(ctx, tsdef.CmdSetDefaultNtp, tsdef.SetDefaultNtpRequest{DefaultNtp: tc.ntp})
		if got := tsStatus(err); got != tc.want {
			t.Errorf("%s: %v, want %v", label, err, tc.want)
			continue
		}
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDefaultNtp)
		switch {
		case tc.want != contract.StatusSuccess && v != nil:
			t.Errorf("%s: refused, DefaultNTP %v", label, v)
		case tc.want == contract.StatusSuccess && tc.ntp.Null && v != nil:
			t.Errorf("%s: DefaultNTP %v, want null", label, v)
		case tc.want == contract.StatusSuccess && !tc.ntp.Null && v != tc.ntp.Value:
			t.Errorf("%s: DefaultNTP %v", label, v)
		}
	}
	failing := &tsSettings{fail: true}
	srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureNtpClient, Store: failing})
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDefaultNtp, tsdef.SetDefaultNtpRequest{DefaultNtp: spec.ValueOf("fd00::1")}); tsStatus(err) != contract.StatusFailure {
		t.Errorf("a failed store: %v, want Failure", err)
	}
}

// A removed fabric's trusted time source is cleared with
// MissingTrustedTimeSource; another fabric's stays.
func TestTimeSyncFabricRemoved(t *testing.T) {
	t.Parallel()
	srv, rec, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tsdef.FeatureTimeSyncClient})
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3})
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTrustedTimeSource, tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.ValueOf(tsdef.FabricScopedTrustedTimeSourceStruct{NodeId: 5, Endpoint: 0})}); err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if _, ok := srv.TrustedTimeSource(); !ok {
		t.Fatal("another fabric's removal cleared the source")
	}
	if err := srv.MatterDropFabric(context.Background(), 3); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if _, ok := srv.TrustedTimeSource(); ok {
		t.Fatal("the source's fabric was removed and it stayed")
	}
	if ids, _ := rec.take(); !slices.Equal(ids, []datatype.EventID{tsdef.EventMissingTrustedTimeSource}) {
		t.Errorf("events %v", ids)
	}
}

// The state survives a restart on the same store (chip's Startup, TimeSynchronizationCluster.cpp:333-353),
// and NTPServerAvailable follows its setter.
func TestTimeSyncPersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	st := &tsSettings{}
	cfg := core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: tzAll, Store: st, NTPServerAvailable: true}
	srv, _, _ := tsServer(t, cfg)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	for cmd, fields := range map[datatype.CommandID]any{
		tsdef.CmdSetTrustedTimeSource: tsdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.ValueOf(tsdef.FabricScopedTrustedTimeSourceStruct{NodeId: 9, Endpoint: 1})},
		tsdef.CmdSetDefaultNtp:        tsdef.SetDefaultNtpRequest{DefaultNtp: spec.ValueOf("fd00::7")},
	} {
		if _, err := srv.MatterInvoke(ctx, cmd, fields); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: -18000, Name: name("America/New_York")}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, tsdef.CmdSetDstOffset, tsdef.SetDstOffsetRequest{DstOffset: []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}}}); err != nil {
		t.Fatal(err)
	}
	again, _, _ := tsServer(t, cfg)
	if tts, ok := again.TrustedTimeSource(); !ok || tts.NodeId != 9 || tts.Endpoint != 1 {
		t.Errorf("TrustedTimeSource %+v %v after the restart", tts, ok)
	}
	if ntp, ok := again.DefaultNTP(); !ok || ntp != "fd00::7" {
		t.Errorf("DefaultNTP %q %v after the restart", ntp, ok)
	}
	if tz, _ := again.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeZone); tz.(spec.List[tsdef.TimeZoneStruct])[0].Offset != -18000 {
		t.Errorf("TimeZone %v after the restart", tz)
	}
	if dst, _ := again.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 1 {
		t.Errorf("DSTOffset %v after the restart", dst)
	}
	if v, _ := again.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrNtpServerAvailable); v != true {
		t.Errorf("NTPServerAvailable %v", v)
	}
	again.SetNTPServerAvailable(context.Background(), false)
	if v, _ := again.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrNtpServerAvailable); v != false {
		t.Errorf("NTPServerAvailable %v after the setter", v)
	}
}

func TestTimeSyncRefusesAnUnknownFeature(t *testing.T) {
	t.Parallel()
	if _, err := core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile(), Features: 1 << 7}); err == nil {
		t.Fatal("an unknown feature bit was accepted")
	}
}

// SetUTCTime answers chip's statuses (TimeSynchronizationCluster.cpp:
// 1112-1138): INVALID_COMMAND for a granularity or a time source outside
// its enum, TimeNotAccepted for NoTimeGranularity and for one coarser than
// the node's MillisecondsGranularity, SUCCESS otherwise; the clock stays.
func TestTimeSyncSetUTCTimeStatuses(t *testing.T) {
	t.Parallel()
	bad := tsdef.TimeSourceEnum(17)
	gnss := tsdef.TimeSourceGnss
	for label, tc := range map[string]struct {
		req         tsdef.SetUtcTimeRequest
		want        contract.Status
		notAccepted bool
	}{
		"milliseconds":        {tsdef.SetUtcTimeRequest{UtcTime: 812_345_678_000_000, Granularity: tsdef.GranularityMillisecondsGranularity}, contract.StatusSuccess, false},
		"microseconds, gnss":  {tsdef.SetUtcTimeRequest{UtcTime: 812_345_678_000_000, Granularity: tsdef.GranularityMicrosecondsGranularity, TimeSource: &gnss}, contract.StatusSuccess, false},
		"granularity 5":       {tsdef.SetUtcTimeRequest{Granularity: 5}, contract.StatusInvalidCommand, false},
		"time source 17":      {tsdef.SetUtcTimeRequest{Granularity: tsdef.GranularityMillisecondsGranularity, TimeSource: &bad}, contract.StatusInvalidCommand, false},
		"seconds is coarser":  {tsdef.SetUtcTimeRequest{Granularity: tsdef.GranularitySecondsGranularity}, contract.StatusFailure, true},
		"minutes is coarser":  {tsdef.SetUtcTimeRequest{Granularity: tsdef.GranularityMinutesGranularity}, contract.StatusFailure, true},
		"no time granularity": {tsdef.SetUtcTimeRequest{Granularity: tsdef.GranularityNoTimeGranularity}, contract.StatusFailure, true},
	} {
		srv, _, _ := tsServer(t, core.TimeSynchronizationConfig{Version: versiontest.Profile()})
		before, _ := srv.UTC()
		_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.CmdSetUtcTime, tc.req)
		if got := tsStatus(err); got != tc.want {
			t.Errorf("%s: %v, want %v", label, err, tc.want)
			continue
		}
		var cs im.MatterClusterStatusError
		if gotCS := errors.As(err, &cs) && clusterStatusIs(cs, uint8(tsdef.StatusCodeTimeNotAccepted)); gotCS != tc.notAccepted {
			t.Errorf("%s: %v, TimeNotAccepted %v", label, err, tc.notAccepted)
		}
		// Success sets the node's UTC to the request's time with its
		// granularity and TimeSource Admin (TimeSynchronizationCluster.cpp:1130-1134); a refusal leaves
		// it.
		after, _ := srv.UTC()
		if tc.want != contract.StatusSuccess {
			if !after.Equal(before) {
				t.Errorf("%s: the node's UTC moved", label)
			}
			continue
		}
		if want := time.UnixMicro(int64(tc.req.UtcTime) + 946684800_000_000); !after.Equal(want) { //nolint:gosec // a test constant
			t.Errorf("%s: UTC %v, want %v", label, after, want)
		}
		if g, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrGranularity); g != uint8(tc.req.Granularity) {
			t.Errorf("%s: Granularity %v, want %d", label, g, tc.req.Granularity)
		}
		if src, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tsdef.AttrTimeSource); src != uint8(tsdef.TimeSourceAdmin) {
			t.Errorf("%s: TimeSource %v, want Admin", label, src)
		}
	}
}

// TestTimeSyncDatabaseMayCallTheServer: DSTOffsetsFor runs with no lock of
// the server held, so it may call the server, and a reader does not wait
// for it. It sees the state before the command.
func TestTimeSyncDatabaseMayCallTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		full := tsdef.TimeZoneDatabaseFull
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		var srv *core.TimeSynchronization
		var seen any
		release := make(chan struct{})
		srv, _, _ = tsServer(t, core.TimeSynchronizationConfig{
			Version:  versiontest.Profile(),
			Features: tsdef.FeatureTimeZone, TimeZoneDatabase: &full,
			DSTOffsetsFor: func(ctx context.Context, _ string) ([]tsdef.DSTOffsetStruct, bool) {
				seen, _ = srv.MatterRead(ctx, tsdef.AttrTimeZone)
				<-release
				return []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}}, true
			},
		})
		type answer struct {
			resp any
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			resp, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("Europe/Berlin")}}})
			answered <- answer{resp, err}
		}()
		synctest.Wait()
		if tz, _ := srv.MatterRead(ctx, tsdef.AttrTimeZone); tz.(spec.List[tsdef.TimeZoneStruct])[0].Name != nil {
			t.Errorf("TimeZone %v while the database is asked, want the default entry", tz)
		}
		close(release)
		got := <-answered
		if got.err != nil || got.resp.(tsdef.SetTimeZoneResponse).DstOffsetRequired {
			t.Errorf("SetTimeZone answered %+v, %v; want the database's offsets taken", got.resp, got.err)
		}
		if tz, ok := seen.(spec.List[tsdef.TimeZoneStruct]); !ok || tz[0].Name != nil {
			t.Errorf("the database saw TimeZone %v, want the default entry", seen)
		}
	})
}

// TestTimeSyncDatabaseOffsetsAreTheActiveZones: a time zone that starts
// while the database is asked leaves the answer for the zone before it
// unused, and SetTimeZone answers that offsets are required.
func TestTimeSyncDatabaseOffsetsAreTheActiveZones(t *testing.T) {
	t.Parallel()
	full := tsdef.TimeZoneDatabaseFull
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var clk *clocktest.Fake
	var srv *core.TimeSynchronization
	srv, _, clk = tsServer(t, core.TimeSynchronizationConfig{
		Version:  versiontest.Profile(),
		Features: tsdef.FeatureTimeZone, TimeZoneDatabase: &full,
		DSTOffsetsFor: func(context.Context, string) ([]tsdef.DSTOffsetStruct, bool) {
			clk.StepWall(2 * time.Hour)
			return []tsdef.DSTOffsetStruct{{Offset: 3600, ValidUntil: spec.NullOf[uint64]()}}, true
		},
	})
	later := epochUs(tsNow) + uint64(time.Hour/time.Microsecond)
	resp, err := srv.MatterInvoke(ctx, tsdef.CmdSetTimeZone, tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: name("A/A")}, {Offset: 7200, ValidAt: later, Name: name("B/B")}}})
	if err != nil {
		t.Fatal(err)
	}
	if !resp.(tsdef.SetTimeZoneResponse).DstOffsetRequired {
		t.Error("the offsets of the zone before were taken for the active one")
	}
	if dst, _ := srv.MatterRead(ctx, tsdef.AttrDstOffset); len(dst.(spec.List[tsdef.DSTOffsetStruct])) != 0 {
		t.Errorf("DSTOffset %v, want none", dst)
	}
}
