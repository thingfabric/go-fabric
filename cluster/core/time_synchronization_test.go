// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

func TestTimeSync_ClusterID(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	if got := ts.MatterDescribe().ID; got != 0x0038 {
		t.Fatalf("description ID = 0x%04X, want 0x0038", got)
	}
}

func TestTimeSync_ReadUTCTimePositive(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	v, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("UTCTime: ok=false")
	}
	// Matter epoch is 2000-01-01; any valid post-2000 host clock gives a
	// positive value.
	if v.(uint64) == 0 {
		t.Fatal("UTCTime = 0, want a post-Matter-epoch value")
	}
}

func TestTimeSync_ReadGranularity(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	v, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("Granularity: ok=false")
	}
	// Expect GranularityMillisecGran (3).
	if v.(uint8) != core.GranularityMillisecGran {
		t.Fatalf("Granularity = %v, want GranularityMillisecGran (%d)", v, core.GranularityMillisecGran)
	}
}

func TestTimeSync_ReadFeatureMapZero(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	v, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) != 0 {
		t.Fatalf("FeatureMap = %v, want 0", v)
	}
}

func TestTimeSync_ReadClusterRevision(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	v, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 2 {
		t.Fatalf("ClusterRevision = %v, want 2", v)
	}
}

func TestTimeSync_ReadUnknownAttrReturnsFalse(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	if _, ok := ts.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF); ok {
		t.Fatal("MatterRead(0xBEEF) = true, want false")
	}
}

func TestTimeSync_WriteReturnsError(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	for attrID, want := range map[uint32]contract.Status{
		0x0000: contract.StatusUnsupportedWrite, 0x0001: contract.StatusUnsupportedWrite, 0xFFFD: contract.StatusUnsupportedWrite,
	} {
		_, err := ts.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID), nil)
		if specserver.StatusOf(err) != want {
			t.Errorf("MatterWrite(0x%04X): status %v (%v), want %v", attrID, specserver.StatusOf(err), err, want)
		}
	}
}

func TestTimeSync_InvokeSetUTCTimeAccepted(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	// SetUTCTime (0x00) is accepted and returns nil (Success) — the bridge
	// does not adjust the host clock but must not return UnsupportedCommand.
	_, err := ts.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, tsdef.SetUtcTimeRequest{UtcTime: 1, Granularity: tsdef.GranularityMillisecondsGranularity})
	if err != nil {
		t.Errorf("MatterInvoke(SetUTCTime/0x00) expected nil, got %v", err)
	}
}

func TestTimeSync_InvokeUnknownCmdReturnsError(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	for _, cmdID := range []uint32{0x01, 0xFF} {
		_, err := ts.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

func TestTimeSync_MatterReportable(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	list := ts.MatterDescribe().Reportable
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Reportable missing attr 0x%04X", want)
		}
	}
}

func TestTimeSync_MatterAttributes(t *testing.T) {
	t.Parallel()
	ts := mustNew(core.NewTimeSynchronization(core.TimeSynchronizationConfig{Version: versiontest.Profile()}))
	list := ts.MatterDescribe().Attributes
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	for _, want := range []uint32{0x0000, 0x0001} {
		if !have[want] {
			t.Errorf("description Attributes missing attr 0x%04X", want)
		}
	}
}
