// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// kindVerifier stands for an administrator's verifier: the window hands it
// on and does not read it.
var kindVerifier = []byte{0x42}

// TestWindowKindTable: what each kind of window says of itself — to the
// AdministratorCommissioning cluster, to a host through the snapshot and
// through the single accessors — and that a close takes all of it back.
func TestWindowKindTable(t *testing.T) {
	t.Parallel()
	admin := core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Discriminator: 0xABC, AdminFabricIndex: 3, AdminVendorID: 0xFFF1}
	basic, enhanced := admin, admin
	basic.IsBasicWindow, enhanced.PAKEPasscodeVerifier = true, kindVerifier
	joint, anonymous := enhanced, enhanced
	joint.JointFabric = true
	anonymous.AdminFabricIndex, anonymous.AdminVendorID = 0, 0
	for name, tc := range map[string]struct {
		params              *core.OpenWindowParams // nil: the node's own window
		status              admdef.CommissioningWindowStatusEnum
		discriminator       uint16
		supplied, joint     bool
		fabricNull, vendorN bool
	}{
		"own":                       {nil, admdef.CommissioningWindowStatusWindowNotOpen, 0, false, false, true, true},
		"administrator's basic":     {&basic, admdef.CommissioningWindowStatusBasicWindowOpen, 0xABC, false, false, false, false},
		"administrator's enhanced":  {&enhanced, admdef.CommissioningWindowStatusEnhancedWindowOpen, 0xABC, true, false, false, false},
		"joint fabric":              {&joint, admdef.CommissioningWindowStatusEnhancedWindowOpen, 0xABC, true, true, false, false},
		"enhanced without a fabric": {&anonymous, admdef.CommissioningWindowStatusEnhancedWindowOpen, 0xABC, true, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := NewDisarmedWindowForTest()
			var err error
			if tc.params == nil {
				err = w.OpenOwnWindow(t.Context(), 180*time.Second)
			} else {
				err = w.OpenWindow(t.Context(), *tc.params)
			}
			if err != nil {
				t.Fatal(err)
			}
			st := w.Snapshot()
			if !st.Open || st.Own != (tc.params == nil) || st.Generation != 1 || st.CloseReason != "" || st.Timeout != 180*time.Second || !st.Deadline.Equal(st.OpenedAt.Add(st.Timeout)) {
				t.Errorf("snapshot %+v", st)
			}
			if st.SuppliedVerifier != tc.supplied || st.JointFabric != tc.joint || st.Discriminator != tc.discriminator {
				t.Errorf("supplied %v, joint %v, discriminator %#x; want %v, %v, %#x", st.SuppliedVerifier, st.JointFabric, st.Discriminator, tc.supplied, tc.joint, tc.discriminator)
			}
			a := w.CurrentWindow(t.Context())
			if a != st.Administrator || a.Status != tc.status || a.AdminFabricIsNull != tc.fabricNull || a.AdminVendorIsNull != tc.vendorN {
				t.Errorf("AdministratorCommissioning %+v, want status %v, fabric null %v, vendor null %v", a, tc.status, tc.fabricNull, tc.vendorN)
			}
			if !tc.fabricNull && (a.AdminFabricIndex != 3 || a.AdminVendorID != 0xFFF1) {
				t.Errorf("administrator %d / %#x", a.AdminFabricIndex, a.AdminVendorID)
			}
			if w.IsOwnWindow() != st.Own || w.HasSuppliedVerifier() != tc.supplied || w.IsJointFabric() != tc.joint || w.Discriminator() != tc.discriminator || w.RequestedDurationSeconds() != 180 {
				t.Error("an accessor disagrees with the snapshot")
			}
			w.CloseFor(WindowClosedByHost)
			closed := w.Snapshot()
			want := WindowState{
				Generation: 1, CloseReason: WindowClosedByHost,
				Administrator: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusWindowNotOpen, AdminFabricIsNull: true, AdminVendorIsNull: true},
			}
			if closed != want {
				t.Errorf("closed: %+v, want %+v", closed, want)
			}
		})
	}
}

// TestWindowOwnRestartIsANewWindow: the node's own window opened again while
// it is open is another window: its generation and its time are new, no close
// is reported, and the attempts of the one before do not count for it.
func TestWindowOwnRestartIsANewWindow(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newAttemptRig(t, newStartedBridge(t))
		r.openOwn(t)
		var states []WindowState
		r.w.OnTransition(func(st WindowState) { states = append(states, st) })
		for range paseMaxErrors - 1 {
			r.b.recordFailedAttempt(t.Context(), attemptPASEPairing)
		}
		time.Sleep(time.Minute)
		r.openOwn(t)
		if len(states) != 1 || !states[0].Open || states[0].Generation != 2 || !states[0].OpenedAt.Equal(time.Now()) {
			t.Fatalf("transitions %+v, want the second window's open alone", states)
		}
		r.b.recordFailedAttempt(t.Context(), attemptPASEPairing)
		if got := r.attempts(); got != 1 || !r.w.isOpen() {
			t.Errorf("%d attempts for the second window, open %v; want 1, open", got, r.w.isOpen())
		}
		// The first window's timer is gone.
		time.Sleep(OwnWindowTimeoutUncommissioned - time.Second)
		if !r.w.isOpen() {
			t.Error("the second window closed before its time")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if st := r.w.Snapshot(); st.Open || st.CloseReason != WindowClosedTimeout {
			t.Errorf("window %+v, want it closed by its timer", st)
		}
	})
}

// TestWindowFabricRemovedClearsOnlyTheFabric: the removal of the
// administrator's fabric leaves the window as it was but for the fabric, and
// is told; another fabric's removal is nothing.
func TestWindowFabricRemovedClearsOnlyTheFabric(t *testing.T) {
	t.Parallel()
	w := NewDisarmedWindowForTest()
	if err := w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, IsBasicWindow: true, AdminFabricIndex: 3, AdminVendorID: 0xFFF1}); err != nil {
		t.Fatal(err)
	}
	var told int
	w.OnTransition(func(WindowState) { told++ })
	want := w.Snapshot()
	w.FabricRemoved(4)
	if got := w.Snapshot(); got != want || told != 0 {
		t.Fatalf("another fabric's removal: %+v, told %d times", got, told)
	}
	w.FabricRemoved(3)
	want.Administrator.AdminFabricIndex, want.Administrator.AdminFabricIsNull = 0, true
	if got := w.Snapshot(); got != want || told != 1 {
		t.Fatalf("the administrator's fabric removed: %+v, told %d times; want %+v, once", got, told, want)
	}
}

// TestWindowShutdownRunsNoHook: the bridge's stop closes the window without
// telling anybody, and nothing opens afterwards.
func TestWindowShutdownRunsNoHook(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		w := NewDisarmedWindowForTest()
		if err := w.OpenOwnWindow(t.Context(), time.Minute); err != nil {
			t.Fatal(err)
		}
		var told int
		w.OnTransition(func(WindowState) { told++ })
		w.stopTimer()
		if st := w.Snapshot(); st.Open || st.CloseReason != WindowClosedShutdown || told != 0 {
			t.Errorf("window %+v, told %d times; want it closed at the shutdown, nobody told", st, told)
		}
		time.Sleep(2 * time.Minute)
		if err := w.OpenOwnWindow(t.Context(), 0); !errors.Is(err, ErrStopped) || told != 0 {
			t.Errorf("an open after the stop: %v, told %d times", err, told)
		}
	})
}

// TestWindowRevokeWhenClosedEndsSessionAndFailSafe: a revoke without an open
// window still ends the PASE session and the fail-safe it armed.
func TestWindowRevokeWhenClosedEndsSessionAndFailSafe(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newLaterWindow(t)
		r.pair(t, 0x22, 2)
		r.w.CloseFor(WindowClosedTimeout)
		if len(r.reg.Sessions()) != 1 || !r.gc.FailSafeArmed() {
			t.Fatal("the window's timer ended the session or its fail-safe")
		}
		if err := r.w.RevokeWindow(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(r.reg.Sessions()) != 0 || r.gc.FailSafeArmed() {
			t.Errorf("sessions %v, fail-safe %v; want none", r.reg.Sessions(), r.gc.FailSafeArmed())
		}
		if st := r.w.Snapshot(); st.CloseReason != WindowClosedTimeout {
			t.Errorf("close reason %q, want the window's own", st.CloseReason)
		}
	})
}

// TestWindowLastFailureIsAnsweredBeforeTheClose: the failure that reaches the
// limit is answered first; then the window closes, and with it its acceptor.
func TestWindowLastFailureIsAnsweredBeforeTheClose(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		r := newAttemptRig(t, newStartedBridge(t))
		r.b.AttachAckTracker(mrp.NewAckTracker(50 * time.Millisecond))
		r.openOwn(t)
		r.b.attachSharedPaseHandler(&errorPaseHandler{err: errors.New("refused by the test")})
		var pendingAtClose int
		r.w.OnTransition(func(st WindowState) {
			if !st.Open {
				pendingAtClose = pendingOnUnsecuredExchange(r.b, paseMaxErrors)
			}
		})
		for i := range paseMaxErrors {
			if !r.w.isOpen() {
				t.Fatalf("the window closed after %d failures", i)
			}
			_ = r.b.dispatchSecureChannel(loopbackSrc(), scHdr(), scProto(mrp.SCOpcodePBKDFParamRequest, datatype.ExchangeID(i+1), false, 0), nil)
		}
		if st := r.w.Snapshot(); st.Open || st.CloseReason != WindowClosedFailedAttempts || !r.b.paseLockedOut() {
			t.Fatalf("window %+v, locked out %v", st, r.b.paseLockedOut())
		}
		if pendingAtClose != 1 {
			t.Errorf("%d reports of the last failure sent as the window closed, want 1", pendingAtClose)
		}
		// The node's own window comes back, and the lockout stays.
		if err := r.w.openOwnWindow(context.Background(), 0, true, nil); err != nil || !r.b.paseLockedOut() {
			t.Errorf("the own window again: %v, locked out %v; want open, still locked out", err, r.b.paseLockedOut())
		}
		r.openOwn(t)
		if r.b.paseLockedOut() {
			t.Error("locked out in a window opened on purpose")
		}
	})
}
