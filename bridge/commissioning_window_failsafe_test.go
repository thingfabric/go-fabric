// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
)

// windowOverGC is a window wired to a GeneralCommissioning server as the
// node wires them (node/commissioning.go).
func windowOverGC(t *testing.T) (*bridge.CommissioningWindow, *core.GeneralCommissioning) {
	t.Helper()
	gc, gcRole := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	w := bridge.MustCommissioningWindowForTest(bridge.CommissioningWindowConfig{FailSafeChecker: gc, FailSafeExpirer: gcRole.Control()})
	return w, gc
}

// TestCommissioningWindow_OpenArmsNoFailSafe: opening a commissioning window arms no fail-safe — the
// commissioner's ArmFailSafe, or the 60 s arm of its PASE session, does, as in matter.js at 2fc8945be
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:70-113,
// openCommissioningWindow opens the window;
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:57-67,
// #handleAddedPaseSessions arms 60 s per PASE session).
func TestCommissioningWindow_OpenArmsNoFailSafe(t *testing.T) {
	t.Parallel()
	w, gc := windowOverGC(t)
	if err := w.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); err != nil {
		t.Fatal(err)
	}
	if gc.FailSafeArmed() {
		t.Fatal("OpenCommissioningWindow armed the fail-safe")
	}
}

// TestCommissioningWindow_RevokeExpiresOnlyThePASEFailSafe:
// RevokeCommissioning expires the fail-safe armed over the PASE session
// and leaves one an administrator armed over CASE alone.
func TestCommissioningWindow_RevokeExpiresOnlyThePASEFailSafe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		ctx         context.Context
		wantExpired bool
	}{
		{"armed over PASE", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), true},
		{"armed over CASE", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w, gc := windowOverGC(t)
			if resp, err := gc.MatterInvoke(c.ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("ArmFailSafe: %+v, %v", resp, err)
			}
			_ = w.RevokeWindow(context.Background())
			if expired := !gc.FailSafeArmed(); expired != c.wantExpired {
				t.Fatalf("after RevokeCommissioning the fail-safe expired=%v, want %v", expired, c.wantExpired)
			}
		})
	}
}

// TestCommissioningWindow_FailSafeCheckerRequired: a window without its
// fail-safe checker is not built, and the zero-value window, which has
// none, answers every OpenWindow Busy — the pre-condition
// core.AdministratorCommissioning checks has no path on which the window
// skips it.
func TestCommissioningWindow_FailSafeCheckerRequired(t *testing.T) {
	t.Parallel()
	if w, err := bridge.NewCommissioningWindow(bridge.CommissioningWindowConfig{}); !errors.Is(err, bridge.ErrFailSafeCheckerMissing) || w != nil {
		t.Fatalf("NewCommissioningWindow without a checker = %v, %v; want nil, ErrFailSafeCheckerMissing", w, err)
	}
	var zero bridge.CommissioningWindow
	if err := zero.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); !errors.Is(err, core.ErrAdmCommBusy) {
		t.Fatalf("zero-value window OpenWindow = %v, want ErrAdmCommBusy", err)
	}
}
