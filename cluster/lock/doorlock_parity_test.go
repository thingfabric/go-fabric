// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/datatype"
)

// fakeLockSource satisfies StateSource for tests.
type fakeLockSource struct{}

func (f *fakeLockSource) IsJammed(_ context.Context) bool                    { return false }
func (f *fakeLockSource) IsLocked(_ context.Context) (locked, observed bool) { return true, true }
func (f *fakeLockSource) LockInvoke(_ context.Context, _ datatype.CommandID) error {
	return nil
}

// TestParity_DoorLock_LockType_SupportedOperatingModes verifies that
// LockType is DeadBolt (0) and SupportedOperatingModes is 0xFFF6.
// 0xFFF6 = alwaysSet (2047 in bits 5-15, 0xFFE0) | vacation | privacy | passage
// with Normal (bit 0) and NoRemoteLockUnlock (bit 3) clear = supported.
// Mirrors matter.js DoorLockServer.ts:119
// ({vacation:true,privacy:true,passage:true,alwaysSet:2047}).
func TestParity_DoorLock_LockType_SupportedOperatingModes(t *testing.T) {
	t.Parallel()
	srv := mustServer(lock.New(context.Background(), lock.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: &fakeLockSource{}}))

	lt, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrLockType)
	if !ok {
		t.Fatal("LockType: ok=false")
	}
	if got := lt.(uint8); got != 0 {
		t.Errorf("LockType = %d, want 0 (DeadBolt)", got)
	}

	som, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrSupportedOperatingModes)
	if !ok {
		t.Fatal("SupportedOperatingModes: ok=false")
	}
	// 0xFFF6: matter.js DoorLockServer.ts:119 initializes
	// {vacation:true,privacy:true,passage:true,alwaysSet:2047}.
	const wantSOM uint16 = 0xFFF6
	if got := som.(uint16); got != wantSOM {
		t.Errorf("SupportedOperatingModes = 0x%04X, want 0x%04X", got, wantSOM)
	}
}

// The StateSource operations, recorded as the command each one is.
func (f *fakeLockSource) LockDoor(ctx context.Context) error {
	return f.LockInvoke(ctx, lockdef.CmdLockDoor)
}

func (f *fakeLockSource) UnlockDoor(ctx context.Context) error {
	return f.LockInvoke(ctx, lockdef.CmdUnlockDoor)
}

func (f *fakeLockSource) UnboltDoor(ctx context.Context) error {
	return f.LockInvoke(ctx, lockdef.CmdUnboltDoor)
}
