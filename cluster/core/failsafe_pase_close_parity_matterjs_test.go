// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestFailSafeEndsWhenThePeerClosesThePASESession: a fail-safe armed over
// a PASE session ends, with the rollback its timeout runs, once the peer
// closes that session — before AddNOC and after it — as matter.js ends
// the fail-safe context on the arming session's closedByPeer
// (packages/protocol/src/common/FailsafeContext.ts:77-86 at 2fc8945be) and
// connectedhomeip on the PASE session's release
// (src/app/server/CommissioningWindowManager.cpp:676-689 at 043d5633). The
// CASE case is connectedhomeip's: a fail-safe armed over CASE is left
// alone, where matter.js would end it too (by_design BD-chip-FailSafeEndsOnPASECloseOnly).
func TestFailSafeEndsWhenThePeerClosesThePASESession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arm     func(*core.GeneralCommissioning) error
		addNOC  bool
		expires bool
	}{
		{"PASE, before AddNOC", func(gc *core.GeneralCommissioning) error { return gc.Ctl().ArmOnPaseSession(context.Background(), 9) }, false, true},
		{"PASE, after AddNOC", func(gc *core.GeneralCommissioning) error { return gc.Ctl().ArmOnPaseSession(context.Background(), 9) }, true, true},
		{"CASE", func(gc *core.GeneralCommissioning) error { return gc.Ctl().ArmFailSafeFor(context.Background(), 60, 2) }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			var got []core.FailSafeExpiry
			gc.SetOnFailSafeExpiryForTest(func(_ context.Context, e core.FailSafeExpiry) { got = append(got, e) })
			if err := tc.arm(gc); err != nil {
				t.Fatal(err)
			}
			if tc.addNOC {
				gc.Ctl().SetCurrentFabric(3)
			}
			gc.Ctl().ExpireFailSafeOnPASEClosed(context.Background())
			if gc.FailSafeArmed() == tc.expires {
				t.Fatalf("armed %v after the PASE session closed, want %v", gc.FailSafeArmed(), !tc.expires)
			}
			if (len(got) == 1) != tc.expires {
				t.Fatalf("rollback ran %d times, want expiry %v", len(got), tc.expires)
			}
			if tc.expires && !got[0].OverPASE {
				t.Errorf("expiry %+v, want armed over PASE", got[0])
			}
			if !tc.expires {
				gc.Ctl().ExpireFailSafe(context.Background())
			}
		})
	}
}

// TestFailSafeOfAPASESession: the fail-safe belongs to the PASE session
// whose arm started it, by the arm at the session's establishment or by its
// ArmFailSafe; another session's extending it does not move it.
func TestFailSafeOfAPASESession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	overPASE := core.WithInvokeSessionID(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModePASE}), 9)
	for name, arm := range map[string]func(*core.GeneralCommissioning) error{
		"armed at its establishment": func(gc *core.GeneralCommissioning) error { return gc.Ctl().ArmOnPaseSession(ctx, 9) },
		"armed by its command": func(gc *core.GeneralCommissioning) error {
			_, err := gc.MatterInvoke(overPASE, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
			if err := arm(gc); err != nil {
				t.Fatal(err)
			}
			if err := gc.Ctl().ArmOnPaseSession(ctx, 10); err != nil {
				t.Fatal(err)
			}
			for _, id := range []datatype.SessionID{0, 10} {
				gc.Ctl().ExpireFailSafeOfPASESession(ctx, id)
				if !gc.FailSafeArmed() {
					t.Fatalf("the end of session %d ended the fail-safe session 9 armed", id)
				}
			}
			gc.Ctl().ExpireFailSafeOfPASESession(ctx, 9)
			if gc.FailSafeArmed() {
				t.Error("armed after the end of the session that armed it")
			}
		})
	}
}
