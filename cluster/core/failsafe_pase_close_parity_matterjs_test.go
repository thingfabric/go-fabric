// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
)

// TestFailSafeEndsWhenThePeerClosesThePASESession: a fail-safe armed over
// a PASE session ends, with the rollback its timeout runs, once the peer
// closes that session — before AddNOC and after it — as matter.js ends
// the fail-safe context on the arming session's closedByPeer
// (packages/protocol/src/common/FailsafeContext.ts:77-86 at effbe2151) and
// connectedhomeip on the PASE session's release
// (src/app/server/CommissioningWindowManager.cpp:676-690 at 043d5633). The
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
			gc := newGencomm(t, core.GeneralCommissioningConfig{})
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
