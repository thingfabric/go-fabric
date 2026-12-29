// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestTimeSnapshotPosixFollowsTimeSynchronization mirrors matter.js
// GeneralDiagnosticsServer.ts:235-251 (timeSnapshot): PosixTimeMs is the
// time now while the node's TimeSynchronization server has a UTCTime, null
// otherwise. TC-DGGEN-2.4 fails a node without TimeSynchronization that
// reports one (TC_DGGEN_2_4.py, step 4a).
func TestTimeSnapshotPosixFollowsTimeSynchronization(t *testing.T) {
	t.Parallel()
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot}))
	snap := func() TimeSnapshotResponse {
		t.Helper()
		v, err := g.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), gendiagCmdTimeSnapshot, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v.(TimeSnapshotResponse)
	}
	if r := snap(); r.PosixTimeMs != nil {
		t.Errorf("without TimeSynchronization PosixTimeMs = %d, want null", *r.PosixTimeMs)
	}
	g = mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, UTCClock: func() (time.Time, bool) { return time.Time{}, false }}))
	if r := snap(); r.PosixTimeMs != nil {
		t.Error("with a null UTCTime PosixTimeMs is set")
	}
	ts := mustNew(NewTimeSynchronization(TimeSynchronizationConfig{Version: versiontest.Profile()}))
	g = mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: gendiagdef.BootReasonPowerOnReboot, UTCClock: ts.UTC}))
	before := time.Now().UnixMilli()
	r := snap()
	if r.PosixTimeMs == nil || int64(*r.PosixTimeMs) < before || int64(*r.PosixTimeMs) > time.Now().UnixMilli() {
		t.Fatalf("PosixTimeMs = %v, want the UTC time now", r.PosixTimeMs)
	}
	utc, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), timeSyncAttrUTCTime)
	if !ok || utc == nil {
		t.Fatal("UTCTime is null on a host clock past the Matter epoch")
	}
	if got := ts.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{timeSyncCmdSetUTCTime}) {
		t.Errorf("AcceptedCommandList = %v, want SetUTCTime", got)
	}
	if got := ts.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("GeneratedCommandList = %v, want empty", got)
	}
}

// A write to a TimeSynchronization attribute is UNSUPPORTED_WRITE: every
// attribute the server serves is read-only.
func TestTimeSynchronizationWriteIsUnsupported(t *testing.T) {
	t.Parallel()
	_, err := mustNew(NewTimeSynchronization(TimeSynchronizationConfig{Version: versiontest.Profile()})).MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), timeSyncAttrUTCTime, uint64(1))
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("write: %v, want UNSUPPORTED_WRITE", err)
	}
}
