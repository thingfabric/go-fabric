// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package valve_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"

	"thingfabric.dev/go-fabric/cluster/valve"
)

// TestDefaultOpenDurationUnchangedIsNoOp: a write of the current
// DefaultOpenDuration — a value or null — succeeds without reaching the
// host and without moving the DataVersion, as connectedhomeip answers it
// kWriteSuccessNoOp (ValveConfigurationAndControlCluster.cpp:165-166 at
// 043d5633); a changed value still reaches the host.
func TestDefaultOpenDurationUnchangedIsNoOp(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	host := fullyObservedHost()
	srv := mustServer(valve.New(valve.Config{Version: versiontest.Profile(), Source: host}))
	version := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(300)); err != nil {
		t.Fatal(err)
	}
	if len(host.defaultSets) != 0 || srv.MatterDataVersion() != version {
		t.Fatalf("an unchanged write reached the host (%d) or moved the DataVersion", len(host.defaultSets))
	}
	host.defaultKnown = false
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, nil); err != nil {
		t.Fatal(err)
	}
	if len(host.defaultSets) != 0 || srv.MatterDataVersion() != version {
		t.Fatal("an unchanged null write reached the host or moved the DataVersion")
	}
	if _, err := srv.MatterWrite(ctx, valvedef.AttrDefaultOpenDuration, uint64(60)); err != nil {
		t.Fatal(err)
	}
	if len(host.defaultSets) != 1 || srv.MatterDataVersion() == version {
		t.Fatal("a changed write did not reach the host or move the DataVersion")
	}
}
