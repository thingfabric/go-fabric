// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/cluster/core"
)

// The node's own commissioning window. RevokeCommissioning
// sees it, WindowStatus reads WindowNotOpen; an
// administrator's window takes its place and is not Busy for it;
// CommissioningComplete, RevokeCommissioning and its timer close it. matter.js:
// packages/protocol/src/protocol/DeviceCommissioner.ts:213-259 at 2fc8945be
// (#open replaces a window no administrator opened) and
// DeviceCommissioner.ts:289-300 (the timer).

func TestOwnWindow_OpenReadsNotOpenButIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := bridge.NewDisarmedWindowForTest()
		var transitions atomic.Int32
		w.OnTransition(func(bridge.WindowState) { transitions.Add(1) })
		if err := w.OpenOwnWindow(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if !w.IsOpen(context.Background()) || !w.IsOwnWindow() {
			t.Fatalf("IsOpen=%v IsOwnWindow=%v after OpenOwnWindow", w.IsOpen(context.Background()), w.IsOwnWindow())
		}
		if snap := w.CurrentWindow(context.Background()); snap.Status != admdef.CommissioningWindowStatusWindowNotOpen || snap.AdminFabricIndex != 0 || snap.AdminVendorID != 0 {
			t.Fatalf("CurrentWindow = %+v; the node's own window reads WindowNotOpen", snap)
		}
		if got := w.RequestedDurationSeconds(); got != 0xFFFF {
			t.Errorf("RequestedDurationSeconds = %d; 48 h clamps to 65535", got)
		}
		// Restarting keeps it open and fires the hook again.
		if err := w.OpenOwnWindow(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if transitions.Load() != 2 {
			t.Errorf("transitions = %d, want 2", transitions.Load())
		}
		w.EndCommissioning()
		if w.IsOpen(context.Background()) || w.IsOwnWindow() {
			t.Fatal("CommissioningComplete must close the node's own window")
		}
		if transitions.Load() != 3 {
			t.Errorf("transitions = %d, want 3", transitions.Load())
		}
	})
}

func TestOwnWindow_DefaultTimeoutFollowsFabricCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := bridge.NewDisarmedWindowForTest()
		w.SetFabricCounter(func(context.Context) (int, error) { return 1, nil })
		if err := w.OpenOwnWindow(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if got := w.RequestedDurationSeconds(); got != 900 {
			t.Errorf("commissioned node: RequestedDurationSeconds = %d, want 900 (15 min)", got)
		}
	})
}

func TestOwnWindow_TimerClosesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := bridge.NewDisarmedWindowForTest()
		closed := make(chan struct{}, 2)
		w.OnTransition(func(bridge.WindowState) {
			if !w.IsOpen(context.Background()) {
				closed <- struct{}{}
			}
		})
		if err := w.OpenOwnWindow(context.Background(), 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatal("the node's own window did not close on its timeout")
		}
		if w.IsOpen(context.Background()) {
			t.Fatal("still open after the timeout")
		}
	})
}

func TestOwnWindow_AdministratorReplacesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := bridge.NewDisarmedWindowForTest()
		if err := w.OpenOwnWindow(context.Background(), 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if err := w.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180}); err != nil {
			t.Fatalf("an administrator's window must replace the node's own, got %v", err)
		}
		if w.IsOwnWindow() || w.CurrentWindow(context.Background()).Status != admdef.CommissioningWindowStatusEnhancedWindowOpen {
			t.Fatalf("after replacement: own=%v status=%v", w.IsOwnWindow(), w.CurrentWindow(context.Background()).Status)
		}
		// The replaced window's timer must not close the administrator's.
		time.Sleep(60 * time.Millisecond) // past the replaced timer, on the bubble's virtual clock
		synctest.Wait()
		if !w.IsOpen(context.Background()) {
			t.Fatal("the replaced own window's timer closed the administrator's window")
		}
		// The node's own window does not replace an administrator's.
		if err := w.OpenOwnWindow(context.Background(), 0); !errors.Is(err, bridge.ErrAdministratorWindowOpen) {
			t.Fatalf("OpenOwnWindow over an administrator's window = %v, want ErrAdministratorWindowOpen", err)
		}
		// A second administrator's window is still Busy.
		if err := w.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180}); !errors.Is(err, core.ErrAdmCommBusy) {
			t.Fatalf("second administrator window = %v, want Busy", err)
		}
	})
}

// TestOwnWindow_RevokeCommissioningClosesIt drives the cluster: matter.js
// AdministratorCommissioningServer.revokeCommissioning answers WindowNotOpen
// only when DeviceCommissioner.windowStatus says no window — the node's own
// counts.
func TestOwnWindow_RevokeCommissioningClosesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := bridge.NewDisarmedWindowForTest()
		ac, err := core.NewAdministratorCommissioning(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), FailSafeArmed: func() bool { return false }})
		if err != nil {
			t.Fatal(err)
		}
		if err := ac.AttachWindowController(w); err != nil {
			t.Fatal(err)
		}
		const revoke = 0x02
		caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
		if _, err := ac.MatterInvoke(caseCtx, revoke, nil); !errors.Is(err, core.ErrAdmCommWindowNotOpen) {
			t.Fatalf("Revoke with no window = %v, want WindowNotOpen", err)
		}
		if err := w.OpenOwnWindow(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := ac.MatterInvoke(caseCtx, revoke, nil); err != nil {
			t.Fatalf("Revoke of the node's own window = %v, want success", err)
		}
		if w.IsOpen(context.Background()) {
			t.Fatal("RevokeCommissioning left the node's own window open")
		}
	})
}
