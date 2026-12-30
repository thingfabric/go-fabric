// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

func TestDiagLogs_ClusterID(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	if got := d.MatterDescribe().ID; got != 0x0032 {
		t.Fatalf("description ID = 0x%04X, want 0x0032", got)
	}
}

func TestDiagLogs_ClusterRevision(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 1 {
		t.Fatalf("ClusterRevision = %v, want 1", v)
	}
}

func TestDiagLogs_ReadFeatureMapZero(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) != 0 {
		t.Fatalf("FeatureMap = %v, want 0", v)
	}
}

func TestDiagLogs_ReadUnknownAttrReturnsFalse(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	for _, attrID := range []uint32{0x0000, 0x0001, 0xBEEF} {
		v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID))
		if ok || v != nil {
			t.Errorf("MatterRead(0x%04X) = (%v, %v), want (nil, false)", attrID, v, ok)
		}
	}
}

func TestDiagLogs_InvokeRetrieveLogsRequest(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	resp, err := d.MatterInvoke(ctx, 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke(RetrieveLogsRequest) error: %v", err)
	}
	if resp == nil {
		t.Fatal("MatterInvoke(RetrieveLogsRequest) resp=nil, want RetrieveLogsResponse")
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusNoLogs {
		t.Fatalf("Status = %d, want StatusNoLogs (%d)", r.Status, diaglogsdef.StatusNoLogs)
	}
	if len(r.LogContent) != 0 {
		t.Fatalf("LogContent len=%d, want 0", len(r.LogContent))
	}
	if r.UtcTimeStamp != nil || r.TimeSinceBoot != nil {
		t.Fatal("NoLogs carries no timestamps (DiagnosticLogsCluster.cpp:44-49)")
	}
}

func TestDiagLogs_InvokeUnknownCmdReturnsError(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, cmdID := range []uint32{0x01, 0x02, 0xFF} {
		_, err := d.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

func TestDiagLogs_WriteReturnsError(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	// A global is UNSUPPORTED_WRITE, as on the wire.
	for attrID, want := range map[uint32]contract.Status{
		0x0000: contract.StatusUnsupportedAttribute, 0xFFFD: contract.StatusUnsupportedWrite, 0xBEEF: contract.StatusUnsupportedAttribute,
	} {
		_, err := d.MatterWrite(ctx, datatype.AttributeID(attrID), nil)
		if specserver.StatusOf(err) != want {
			t.Errorf("MatterWrite(0x%04X): status %v (%v), want %v", attrID, specserver.StatusOf(err), err, want)
		}
	}
}

type fakeLogProvider struct {
	payload []byte
	err     error
}

func (f *fakeLogProvider) Logs(_ context.Context, _ diaglogsdef.IntentEnum) ([]byte, error) {
	return f.payload, f.err
}

func TestDiagLogs_AttachProvider_NilProvider(t *testing.T) {
	t.Parallel()
	// No provider must not panic.
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: nil}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke after nil provider: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusNoLogs {
		t.Fatalf("Status = %d, want StatusNoLogs", r.Status)
	}
}

func TestDiagLogs_AttachProvider_SuccessSmallPayload(t *testing.T) {
	t.Parallel()
	want := []byte("hello logs")
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{payload: want}}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusSuccess {
		t.Fatalf("Status = %d, want StatusSuccess", r.Status)
	}
	if !bytes.Equal(r.LogContent, want) {
		t.Fatalf("LogContent = %q, want %q", r.LogContent, want)
	}
}

// TestDiagLogs_AttachProvider_LargePayloadNewestBytes: the response
// payload protocol answers Success with the newest 1024 bytes — chip's
// GetLogForIntent fills a kMaxLogContentSize buffer with "the newest
// diagnostic log entries" (DiagnosticLogsProviderDelegate.h:112-113,
// DiagnosticLogsCluster.cpp:76-95 at the harness pin).
func TestDiagLogs_AttachProvider_LargePayloadNewestBytes(t *testing.T) {
	t.Parallel()
	big := append(bytes.Repeat([]byte("X"), core.MatterDiagnosticLogsInlineCap), []byte("newest")...)
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{payload: big}}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusSuccess {
		t.Fatalf("Status = %d, want StatusSuccess", r.Status)
	}
	if len(r.LogContent) != core.MatterDiagnosticLogsInlineCap || !bytes.HasSuffix(r.LogContent, []byte("newest")) {
		t.Fatalf("LogContent len = %d, want the newest %d bytes", len(r.LogContent), core.MatterDiagnosticLogsInlineCap)
	}
}

// TestDiagLogs_AttachProvider_ProviderError: a failing provider is Denied
// (DiagnosticLogsCluster.cpp:93 at the harness pin).
func TestDiagLogs_AttachProvider_ProviderError(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{err: errors.New("transient I/O failure")}}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke must not return IM error on provider failure: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusDenied {
		t.Fatalf("Status = %d, want StatusDenied", r.Status)
	}
	if r.UtcTimeStamp != nil || r.TimeSinceBoot != nil {
		t.Fatal("a failure carries no timestamps (DiagnosticLogsCluster.cpp:44-49)")
	}
}

func TestDiagLogs_AttachProvider_EmptyPayloadIsNoLogs(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{payload: []byte{}}}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.Status != diaglogsdef.StatusNoLogs {
		t.Fatalf("Status = %d, want StatusNoLogs for empty payload", r.Status)
	}
}

func TestDiagLogs_ConfigBootEpoch(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-5 * time.Second)
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), BootEpoch: past, Provider: &fakeLogProvider{payload: []byte("x")}}))
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	r := resp.(diaglogsdef.RetrieveLogsResponse)
	if r.TimeSinceBoot == nil {
		t.Fatal("no TimeSinceBoot")
	}
	// TimeSinceBoot is systime-us (diagnostic-logs.element.ts:37): the
	// ~5 s offset must read as microseconds — at least 4 s and well under
	// a minute. A nanosecond value is a thousand times too large and
	// trips the upper bound.
	if *r.TimeSinceBoot < uint64(4*time.Second/time.Microsecond) {
		t.Fatalf("TimeSinceBoot = %d us, want >= 4s (boot epoch shifted)", *r.TimeSinceBoot)
	}
	if *r.TimeSinceBoot > uint64(time.Minute/time.Microsecond) {
		t.Fatalf("TimeSinceBoot = %d, want < 60s in microseconds (systime-us) — a nanosecond value is 1000x too large", *r.TimeSinceBoot)
	}
}

// TestDiagLogs_RequestPayload: the request is the generated one, by value or
// by pointer; anything else is INVALID_COMMAND and reaches no provider.
func TestDiagLogs_RequestPayload(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{payload: []byte("x")}}))
	req := diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentCrashLogs}
	for _, fields := range []any{req, &req} {
		resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, fields)
		if r, _ := resp.(diaglogsdef.RetrieveLogsResponse); err != nil || r.Status != diaglogsdef.StatusSuccess {
			t.Errorf("%T: %+v, %v; want the logs", fields, resp, err)
		}
	}
	for _, fields := range []any{nil, map[uint8]any{0: uint8(1)}, "unexpected"} {
		_, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, fields)
		if got := specserver.StatusOf(err); got != contract.StatusInvalidCommand {
			t.Errorf("%T: status %v (%v), want InvalidCommand", fields, got, err)
		}
	}
}

func TestDiagLogs_MatterAcceptedCommands(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	list := d.MatterDescribe().AcceptedCommands
	if len(list) == 0 {
		t.Fatal("description AcceptedCommands is empty")
	}
	// RetrieveLogsRequest = 0x00 must be listed.
	if slices.Contains(list, 0x00) {
		return
	}
	t.Fatalf("description AcceptedCommands = %v — missing RetrieveLogsRequest (0x00)", list)
}

func TestDiagLogs_MatterGeneratedCommands(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	list := d.MatterDescribe().GeneratedCommands
	if len(list) == 0 {
		t.Fatal("description GeneratedCommands is empty")
	}
	// RetrieveLogsResponse = 0x01 must be listed.
	if slices.Contains(list, 0x01) {
		return
	}
	t.Fatalf("description GeneratedCommands = %v — missing RetrieveLogsResponse (0x01)", list)
}

func TestDiagLogs_MatterReportableIsEmpty(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	list := d.MatterDescribe().Reportable
	if len(list) != 0 {
		t.Fatalf("description Reportable = %v, want nil/empty (no push-able attrs)", list)
	}
}

func TestDiagLogs_MatterAttributesIsEmpty(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()}))
	list := d.MatterDescribe().Attributes
	if len(list) != 0 {
		t.Fatalf("description Attributes = %v, want nil/empty (globals only)", list)
	}
}

// TestDiagLogs_UTCTimeStampIsMatterEpochMicros pins the units of
// RetrieveLogsResponse.UtcTimeStamp: epoch-us per
// diagnostic-logs.element.ts:36, i.e. microseconds since the Matter epoch
// 2000-01-01T00:00:00Z — the same conversion TimeSynchronization.UTCTime
// uses in this package. A Unix-epoch nanosecond value is on the wrong
// epoch and 1000x too large.
func TestDiagLogs_UTCTimeStampIsMatterEpochMicros(t *testing.T) {
	t.Parallel()
	d := mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile(), Provider: &fakeLogProvider{payload: []byte("x")}}))
	before := time.Now()
	resp, err := d.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, diaglogsdef.RetrieveLogsRequestRequest{})
	if err != nil {
		t.Fatalf("MatterInvoke: %v", err)
	}
	after := time.Now()
	r := resp.(diaglogsdef.RetrieveLogsResponse)

	// Matter epoch offset from Unix: 30 years + 7 leap days = 946684800 s
	// (Matter §7.19.2.3, as in time_synchronization.go).
	const matterEpochOffsetSec int64 = 946684800
	lo := uint64(before.UnixMicro() - matterEpochOffsetSec*1_000_000)
	hi := uint64(after.UnixMicro() - matterEpochOffsetSec*1_000_000)
	if r.UtcTimeStamp == nil || *r.UtcTimeStamp < lo || *r.UtcTimeStamp > hi {
		t.Fatalf("UTCTimeStamp = %d, want Matter-epoch microseconds in [%d, %d]", deref(r.UtcTimeStamp), lo, hi)
	}
}
