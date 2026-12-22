// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
)

// openAdmin opens an administrator's window on w and returns its
// generation.
func openAdmin(t *testing.T, w *CommissioningWindow) uint64 {
	t.Helper()
	generation, err := w.openWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Discriminator: 0xABC})
	if err != nil {
		t.Fatal(err)
	}
	return generation
}

// TestLateEndOfAWindowLeavesTheNextOne: what is left to do to a window
// after it closed — the revoke of its failed open, the close of its failed
// attempts, its opener's restore — leaves the window opened since alone.
func TestLateEndOfAWindowLeavesTheNextOne(t *testing.T) {
	t.Parallel()
	w := NewDisarmedWindowForTest()
	evicted := 0
	w.setSessionOwner(func(context.Context) { evicted++ })
	first := openAdmin(t, w)
	w.CloseFor(WindowClosedByHost)
	second := openAdmin(t, w)

	if err := w.revokeOnly(t.Context(), WindowClosedOpenFailed, first); err != nil {
		t.Fatal(err)
	}
	w.closeOnly(WindowClosedFailedAttempts, first)
	if w.setRestoreOf(first, func() { t.Error("the first window's restore ran at the second's close") }) {
		t.Error("the first window's restore was recorded for the second")
	}
	if st := w.Snapshot(); !st.Open || st.Generation != second || evicted != 0 {
		t.Fatalf("window %+v, %d evictions; want the second window %d open and none", st, evicted, second)
	}
	w.closeOnly(WindowClosedFailedAttempts, second)
	if st := w.Snapshot(); st.Open || st.CloseReason != WindowClosedFailedAttempts {
		t.Errorf("window %+v, want the second one closed", st)
	}
}

// TestCommissioningCompleteEndsItsOwnWindow: the end of a commissioning
// closes the window its fail-safe was armed in and the node's own, and
// leaves the window an administrator opened once that fail-safe ended. A
// server that reports no fail-safe closes whatever is open.
func TestCommissioningCompleteEndsItsOwnWindow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tracked, reopen, own, stays bool
	}{
		"its window":                         {tracked: true},
		"an administrator's opened since":    {tracked: true, reopen: true, stays: true},
		"the node's own opened since":        {tracked: true, reopen: true, own: true},
		"opened since, no fail-safe tracked": {reopen: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newUnstartedBridge(t)
			w := openedWindow(t, b)
			if tc.tracked {
				b.trackFailSafeAttempt(t.Context(), true)
			}
			if tc.reopen {
				w.CloseFor(WindowClosedTimeout)
				if tc.own {
					if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
						t.Fatal(err)
					}
				} else {
					openAdmin(t, w)
				}
			}
			commissioningSessions{b}.EndCommissioning()
			if got := w.isOpen(); got != tc.stays {
				t.Errorf("window open = %v, want %v", got, tc.stays)
			}
		})
	}
}
