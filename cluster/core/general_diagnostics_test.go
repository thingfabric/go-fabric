// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

func TestGenDiag_ClusterID(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	if got := g.MatterDescribe().ID; got != 0x0033 {
		t.Fatalf("description ID = 0x%04X, want 0x0033", got)
	}
}

func TestGenDiag_ClusterRevision(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 3 {
		t.Fatalf("ClusterRevision = %v, want 3", v)
	}
}

// TestGenDiag_ReadNetworkInterfaces reads `NetworkInterfaces` (Matter
// §11.12.6.1) from the host the test runs on: a list of at most 8 named
// entries. It may be empty — the server adds no entry of its own
// (TestGeneralDiagnosticsNetworkInterfacesSelection holds the selection).
func TestGenDiag_ReadNetworkInterfaces(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("NetworkInterfaces: ok=false")
	}
	list, ok := v.(spec.List[gendiagdef.NetworkInterface])
	if !ok {
		t.Fatalf("NetworkInterfaces type = %T, want spec.List[gendiagdef.NetworkInterface]", v)
	}
	if len(list) > 8 {
		t.Fatalf("NetworkInterfaces has %d entries, want at most 8", len(list))
	}
	// Every entry must carry a non-empty Name.
	for i, entry := range list {
		if entry.Name == "" {
			t.Errorf("entry[%d] has empty Name", i)
		}
	}
}

func TestGenDiag_ReadRebootCount(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("RebootCount: ok=false")
	}
	// Unseeded, RebootCount is 0, as matter.js starts an unset count
	// (GeneralDiagnosticsServer.ts:159-163 at 2fc8945be).
	if v.(uint16) != 0 {
		t.Fatalf("RebootCount = %v, want 0", v)
	}
	// The reportable attributes are served ones.
	for _, id := range g.MatterDescribe().Reportable {
		if _, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok {
			t.Errorf("description Reportable lists 0x%04X, which MatterRead does not serve", id)
		}
	}
}

func TestGenDiag_ReadUpTimeNonNegative(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("UpTime: ok=false")
	}
	up := v.(uint64)
	if up > 1<<62 {
		t.Fatalf("UpTime suspiciously large: %d", up)
	}
}

func TestGenDiag_BootReasonAttributeUnimplemented(t *testing.T) {
	t.Parallel()
	// BootReason (0x0004) is optional (matter.js
	// general-diagnostics.element.ts:33 at 2fc8945be) and not served; the
	// value goes out with the BootReason event of §11.12.8.4, which
	// EmitBootReason fires (by_design L1-D06).
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	if _, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004); ok {
		t.Fatal("BootReason: attribute should be unimplemented")
	}
}

func TestGenDiag_FaultListsAttributesUnimplemented(t *testing.T) {
	t.Parallel()
	// ActiveHardwareFaults / ActiveRadioFaults / ActiveNetworkFaults
	// are optional (§11.12.6) and served only with a host's fault port
	// (GeneralDiagnosticsConfig.Faults).
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	for _, attrID := range []uint32{0x0005, 0x0006, 0x0007} {
		if _, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID)); ok {
			t.Fatalf("attr 0x%04X: should be unimplemented without a fault port", attrID)
		}
	}
}

func TestGenDiag_ReadTestEventTriggersEnabled(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008)
	if !ok {
		t.Fatal("TestEventTriggersEnabled: ok=false")
	}
	if v.(bool) != false {
		t.Fatal("TestEventTriggersEnabled = true, want false")
	}
}

func TestGenDiag_UpTimeMonotonicallyNonDecreasing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(1_700_000_000, 0))
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Clock: fake}))
	v1, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	up1 := v1.(uint64)
	fake.Advance(10 * time.Second)
	v2, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	up2 := v2.(uint64)
	if up2 < up1 {
		t.Fatalf("UpTime decreased: %d → %d", up1, up2)
	}
	if up2-up1 != 10 {
		t.Fatalf("UpTime %d → %d across a 10 s advance, want +10", up1, up2)
	}
	fake.StepWall(-time.Hour) // a wall-clock step back does not move UpTime back
	if v3, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002); v3.(uint64) < up2 {
		t.Fatalf("UpTime %d → %d across a wall-clock step back", up2, v3)
	}
}

func TestGenDiag_WriteReturnsError(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	_, err := g.MatterWrite(ctx, 0x0001, uint16(0))
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("RebootCount write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
}

func TestGenDiag_InvokeReturnsError(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	// 0x00 TestEventTrigger (no key configured) and 0xFF (unknown) must
	// reject; 0x01 TimeSnapshot is implemented — see
	// TestGenDiag_TimeSnapshot.
	for _, cmdID := range []uint32{0x00, 0xFF} {
		_, err := g.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if err == nil {
			t.Errorf("MatterInvoke(0x%02X) expected error, got nil", cmdID)
		}
	}
}

// genDiagStatusCoder is a local alias for the MatterStatusCode() method
// [im.StatusCodeError] carries. Deliberately does not embed Error() so
// errorlint does not mistake the assertion below for an error-unwrap check —
// mirrors the statusCoder helper in matter_negative_write_parity_test.go.
type genDiagStatusCoder interface {
	MatterStatusCode() contract.Status
}

// TestGenDiag_TestEventTrigger_ReturnsConstraintError asserts that invoking
// TestEventTrigger (0x00, conformance M) fails with a typed
// [im.StatusCodeError] carrying [contract.StatusConstraintError] — the server
// has no test-event enable key configured, so every invocation is rejected as
// matter.js's #assertEnableKey rejects one while the triggers are disabled
// (GeneralDiagnosticsServer.ts:213-216 at 2fc8945be).
func TestGenDiag_TestEventTrigger_ReturnsConstraintError(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	key := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	_, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, map[uint8]any{0: key, 1: uint64(1)})
	if err == nil {
		t.Fatal("TestEventTrigger: expected error, got nil")
	}
	sc, ok := err.(genDiagStatusCoder)
	if !ok {
		t.Fatalf("TestEventTrigger error %v (%T) does not implement im.StatusCodeError", err, err)
	}
	if got := sc.MatterStatusCode(); got != contract.StatusConstraintError {
		t.Errorf("MatterStatusCode() = %v, want StatusConstraintError", got)
	}
}

// TestGenDiag_MatterAcceptedCommands_IncludesTestEventTrigger asserts that
// TestEventTrigger (0x00, conformance M) is enumerated in
// The description's AcceptedCommands alongside TimeSnapshot (0x01) — the mandatory
// command is advertised also by a server without an enable key.
func TestGenDiag_MatterAcceptedCommands_IncludesTestEventTrigger(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	list := g.MatterDescribe().AcceptedCommands
	for _, want := range []uint32{0x00, 0x01} {
		if !slices.Contains(list, datatype.CommandID(want)) {
			t.Errorf("description AcceptedCommands = %v — missing 0x%02X", list, want)
		}
	}
}

func TestGenDiag_TimeSnapshot(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	resp, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x01, nil)
	if err != nil {
		t.Fatalf("TimeSnapshot: %v", err)
	}
	r, ok := resp.(core.TimeSnapshotResponse)
	if !ok {
		t.Fatalf("response = %T, want core.TimeSnapshotResponse", resp)
	}
	// PosixTimeMs is null without a TimeSynchronization UTC time, as
	// matter.js GeneralDiagnosticsServer.ts timeSnapshot answers it (and
	// TC-DGGEN-2.4 requires).
	if r.PosixTimeMs != nil {
		t.Errorf("PosixTimeMs = %d, want null", *r.PosixTimeMs)
	}
	if r.SystemTimeMs > 60_000 {
		t.Errorf("SystemTimeMs = %d for a cluster built just now", r.SystemTimeMs)
	}
}

// TestGenDiag_DataModelTest pins the DMTEST surface matter.js requires above
// a MaxPathsPerInvoke of one (GeneralDiagnosticsServer.ts
// #assertDataModelTest, payloadTestRequest): the feature bit, the
// PayloadTestRequest / PayloadTestResponse pair in the command lists, and
// the request's checks — disabled triggers or a wrong key ConstraintError,
// Count above 2048 ConstraintError, an oversized payload ResourceExhausted,
// otherwise Count copies of Value. connectedhomeip's TC-IDM-1.4 sends the
// request (PayloadTestRequest, src/python_testing/TC_IDM_1_4.py:336-340 at
// 043d5633).
func TestGenDiag_DataModelTest(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	if fm, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC); fm != uint32(1) {
		t.Errorf("FeatureMap = %v, want DMTEST (1)", fm)
	}
	if !slices.Contains(g.MatterDescribe().AcceptedCommands, 0x03) || !slices.Contains(g.MatterDescribe().GeneratedCommands, 0x04) {
		t.Errorf("command lists %v / %v lack PayloadTestRequest / PayloadTestResponse",
			g.MatterDescribe().AcceptedCommands, g.MatterDescribe().GeneratedCommands)
	}
	key := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	req := func(count uint64) map[uint8]any { return map[uint8]any{0: key, 1: uint64(0x5A), 2: count} }
	status := func(fields any) (contract.Status, any) {
		resp, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x03, fields)
		if err == nil {
			return contract.StatusSuccess, resp
		}
		sc, ok := err.(genDiagStatusCoder)
		if !ok {
			t.Fatalf("error %v is not a status", err)
		}
		return sc.MatterStatusCode(), nil
	}
	if s, _ := status(req(4)); s != contract.StatusConstraintError {
		t.Errorf("triggers disabled: %v, want ConstraintError", s)
	}
	g = mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{
		Version:    versiontest.Profile(),
		BootReason: gendiagdef.BootReasonPowerOnReboot, TestEnableKey: key,
		TestEventTriggers: triggerFunc(func(context.Context, uint64) error { return nil }),
	}))
	s, resp := status(req(4))
	if s != contract.StatusSuccess {
		t.Fatalf("enabled: %v", s)
	}
	if got := resp.(gendiagdef.PayloadTestResponse).Payload; !bytes.Equal(got, []byte{0x5A, 0x5A, 0x5A, 0x5A}) {
		t.Errorf("payload %x", got)
	}
	if s, _ := status(req(2049)); s != contract.StatusConstraintError {
		t.Errorf("Count 2049: %v, want ConstraintError", s)
	}
	if s, _ := status(req(2048)); s != contract.StatusResourceExhausted {
		t.Errorf("Count 2048: %v, want ResourceExhausted", s)
	}
	bad := append([]byte(nil), key...)
	bad[0] = 9
	if s, _ := status(map[uint8]any{0: bad, 1: uint64(1), 2: uint64(1)}); s != contract.StatusConstraintError {
		t.Errorf("wrong key: %v, want ConstraintError", s)
	}
}

// TestGenDiag_MatterEventsContainsBootReason asserts that
// The description's Events() returns event-id 0x0003 (BootReason).
func TestGenDiag_MatterEventsContainsBootReason(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	events := g.MatterDescribe().Events
	if slices.Contains(events, 0x0003) {
		return
	}
	t.Fatalf("description Events = %v — missing BootReason (0x0003)", events)
}

// TestGenDiag_EmitBootReason_FiresEvent asserts that EmitBootReason
// fires the Matter §11.12.8.4 BootReason event (cluster=0x0033,
// event=0x0003, priority=Critical) with the configured BootReason
// value in the payload. Mirrors matter.js
// packages/node/src/behaviors/general-diagnostics/
// GeneralDiagnosticsServer.ts startup-event emission.
func TestGenDiag_EmitBootReason_FiresEvent(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonSoftwareReset}))
	emitter := &fakeEmitter{}
	g.SetMatterEventEmitter(emitter)
	g.SetEndpoint(0)

	g.EmitBootReason(context.Background())

	emitter.mu.Lock()
	got := append([]recordedEvent(nil), emitter.events...)
	emitter.mu.Unlock()

	if len(got) != 1 {
		t.Fatalf("expected 1 emitted event, got %d", len(got))
	}
	ev := got[0]
	if ev.endpoint != 0 {
		t.Errorf("endpoint = %d, want 0", ev.endpoint)
	}
	if ev.cluster != 0x0033 {
		t.Errorf("cluster = 0x%04X, want 0x0033 (GeneralDiagnostics)", ev.cluster)
	}
	if ev.event != 0x0003 {
		t.Errorf("event = 0x%04X, want 0x0003 (BootReason)", ev.event)
	}
	if ev.priority != contract.EventPriorityCritical {
		t.Errorf("priority = %v, want Critical", ev.priority)
	}
	payload, ok := ev.data.(gendiagdef.BootReasonEvent)
	if !ok {
		t.Fatalf("data = %T, want gendiagdef.BootReasonEvent", ev.data)
	}
	if payload.BootReason != gendiagdef.BootReasonSoftwareReset {
		t.Errorf("BootReason = %d, want %d (SoftwareReset)", payload.BootReason, gendiagdef.BootReasonSoftwareReset)
	}
}

// TestGenDiag_EmitBootReason_NoOpWhenEmitterNil asserts that calling
// EmitBootReason before SetMatterEventEmitter does not panic and emits
// no events.
func TestGenDiag_EmitBootReason_NoOpWhenEmitterNil(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, Logger: slog.New(slog.NewTextHandler(&buf, nil))}))
	// No emitter wired — must not panic, and says so in the log.
	g.EmitBootReason(context.Background())
	if !strings.Contains(buf.String(), "matter.general_diagnostics.emit_bootreason_skipped") {
		t.Fatalf("log = %q, want the skipped-emit record", buf.String())
	}
	// Nothing was held back for a later emitter.
	emitter := &fakeEmitter{}
	g.SetMatterEventEmitter(emitter)
	emitter.mu.Lock()
	n := len(emitter.events)
	emitter.mu.Unlock()
	if n != 0 {
		t.Fatalf("an emitter wired after the skipped emit received %d events, want 0", n)
	}
}

func TestGenDiag_UpTimeSeconds(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	up := g.UpTimeSeconds()
	if up > 1<<32 {
		t.Fatalf("UpTimeSeconds suspiciously large: %d", up)
	}
}

func TestGenDiag_SetPersistedCounters(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, RebootCount: 42}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("RebootCount: ok=false with Config.RebootCount")
	}
	if v.(uint16) != 42 {
		t.Fatalf("RebootCount = %v, want 42", v)
	}
}

func TestGenDiag_MatterDataVersionNonZero(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	// DataVersion is seeded at construction with a non-zero sentinel so
	// DataVersionFilter=0 doesn't produce false-positive cache hits.
	if g.MatterDataVersion() == 0 {
		t.Fatal("MatterDataVersion() = 0 — expected non-zero sentinel")
	}
}

func TestGenDiag_MatterReportable(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	list := g.MatterDescribe().Reportable
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	// UpTime (0x0002) is always reportable.
	if !have[0x0002] {
		t.Errorf("description Reportable missing UpTime (0x0002)")
	}
}

func TestGenDiag_MatterAttributes(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	list := g.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001, 0x0002, 0x0008} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}

func TestGenDiag_MatterAcceptedCommands(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	list := g.MatterDescribe().AcceptedCommands
	if slices.Contains(list, 0x01) {
		return
	}
	t.Fatalf("description AcceptedCommands = %v — missing TimeSnapshot (0x01)", list)
}

func TestGenDiag_MatterGeneratedCommands(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	list := g.MatterDescribe().GeneratedCommands
	if slices.Contains(list, 0x02) {
		return
	}
	t.Fatalf("description GeneratedCommands = %v — missing TimeSnapshotResponse (0x02)", list)
}

func TestGenDiag_NetworkInterfacesHardwareAddressConstraint(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("NetworkInterfaces: ok=false")
	}
	list := v.(spec.List[gendiagdef.NetworkInterface])
	// Every entry must have HardwareAddress exactly 6 or 8 bytes, the
	// hwadr type.
	for i, entry := range list {
		if n := len(entry.HardwareAddress); n != 6 && n != 8 {
			t.Errorf("entry[%d] HardwareAddress len=%d; must be 6 or 8", i, n)
		}
	}
}

// TestGenDiag_TotalOperationalTimeKeepsPartHours pins matter.js
// GeneralDiagnosticsServer.ts: the persisted counter is a duration and the
// attribute is Hours.of(counter + elapsed), floored — so 30 minutes from
// each of two runs make an hour. A negative seed counts as zero.
func TestGenDiag_TotalOperationalTimeKeepsPartHours(t *testing.T) {
	t.Parallel()
	seeded := func(d time.Duration) *core.GeneralDiagnostics {
		return mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, OperationalTime: d}))
	}
	g := seeded(59*time.Minute + 59*time.Second)
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003); v != uint32(0) {
		t.Fatalf("TotalOperationalHours = %v at 59m59s; want 0", v)
	}
	if d := g.TotalOperationalTime(); d < 59*time.Minute+59*time.Second || d > time.Hour {
		t.Fatalf("TotalOperationalTime = %v", d)
	}
	g = seeded(2*time.Hour + 30*time.Minute)
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003); v != uint32(2) {
		t.Fatalf("TotalOperationalHours = %v at 2h30m; want 2", v)
	}
	g = seeded(-time.Hour)
	if d := g.TotalOperationalTime(); d < 0 || d > time.Minute {
		t.Fatalf("a negative seed must count as zero; TotalOperationalTime = %v", d)
	}
}

func TestGenDiag_TotalOperationalHoursReadable(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	v, ok := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // TotalOperationalHours
	if !ok {
		t.Fatal("TotalOperationalHours: ok=false")
	}
	_ = v.(uint32)
}

// TestGenDiag_TestEventTriggersEnabled pins the armed path against matter.js
// GeneralDiagnosticsServer.ts: TestEventTriggersEnabled reads true once a
// key and handler are configured; an all-zero or wrong key answers
// ConstraintError; the right key reaches the handler with the trigger; a
// trigger the handler refuses answers InvalidCommand (triggerTestEvent's
// default), and a handler's own status passes through.
func TestGenDiag_TestEventTriggersEnabled(t *testing.T) {
	t.Parallel()
	g := mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008); v != false {
		t.Fatalf("TestEventTriggersEnabled before arming = %v", v)
	}
	key := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	var got uint64
	g = mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{
		Version:    versiontest.Profile(),
		BootReason: gendiagdef.BootReasonPowerOnReboot, TestEnableKey: key,
		TestEventTriggers: triggerFunc(func(_ context.Context, trigger uint64) error {
			switch trigger {
			case 0x005c00000000009c:
				got = trigger
				return nil
			case 0xdead:
				return im.ErrUnsupportedCommand
			}
			return errors.New("unsupported trigger")
		}),
	}))
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008); v != true {
		t.Fatalf("TestEventTriggersEnabled after arming = %v", v)
	}
	status := func(fields any) contract.Status {
		t.Helper()
		_, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, fields)
		if err == nil {
			return contract.StatusSuccess
		}
		sc, ok := err.(genDiagStatusCoder)
		if !ok {
			t.Fatalf("error %v is not a status", err)
		}
		return sc.MatterStatusCode()
	}
	if s := status(map[uint8]any{0: make([]byte, 16), 1: uint64(0x005c00000000009c)}); s != contract.StatusConstraintError {
		t.Errorf("all-zero key: %v, want ConstraintError", s)
	}
	wrong := append([]byte(nil), key...)
	wrong[15] ^= 0xFF
	if s := status(map[uint8]any{0: wrong, 1: uint64(0x005c00000000009c)}); s != contract.StatusConstraintError {
		t.Errorf("wrong key: %v, want ConstraintError", s)
	}
	if s := status(gendiagdef.TestEventTriggerRequest{EnableKey: key, EventTrigger: 0x005c00000000009c}); s != contract.StatusSuccess || got != 0x005c00000000009c {
		t.Errorf("right key: %v, handler saw 0x%X", s, got)
	}
	if s := status(map[uint8]any{0: key, 1: uint64(7)}); s != contract.StatusInvalidCommand {
		t.Errorf("unsupported trigger: %v, want InvalidCommand", s)
	}
	if s := status(map[uint8]any{0: key, 1: uint64(0xdead)}); s != contract.StatusUnsupportedCommand {
		t.Errorf("handler status: %v, want the handler's UnsupportedCommand", s)
	}
	// An all-zero key is matter.js's "not enabled" (GeneralDiagnosticsServer.ts
	// initialize, :144-154 at 2fc8945be).
	g, err := core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{
		Version:    versiontest.Profile(),
		BootReason: gendiagdef.BootReasonPowerOnReboot, TestEnableKey: make([]byte, 16),
		TestEventTriggers: triggerFunc(func(context.Context, uint64) error { return nil }),
	})
	if err != nil {
		t.Fatalf("an all-zero key: %v", err)
	}
	if v, _ := g.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0008); v != false {
		t.Errorf("TestEventTriggersEnabled after an all-zero key = %v", v)
	}
}

// triggerFunc is a function as a [contract.TestEventTriggerHandler].
type triggerFunc func(ctx context.Context, trigger uint64) error

func (f triggerFunc) HandleTestEventTrigger(ctx context.Context, trigger uint64) error {
	return f(ctx, trigger)
}
