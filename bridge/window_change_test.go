// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
)

// TestWindowChangeIsTheClustersView: the callbacks of OnWindowChange run once
// for every change of what CurrentWindow answers and for no other
// transition — the node's own window is none —, before the transition's own
// callbacks, and no more once stopped.
func TestWindowChangeIsTheClustersView(t *testing.T) {
	t.Parallel()
	w := NewDisarmedWindowForTest()
	var heard []string
	stop := w.OnWindowChange(func() { heard = append(heard, "change") })
	w.OnTransition(func(WindowState) { heard = append(heard, "transition") })
	want := func(step string, n int) {
		t.Helper()
		changes := 0
		for i, h := range heard {
			if h == "change" {
				changes++
				if i+1 == len(heard) || heard[i+1] != "transition" {
					t.Errorf("%s: %v, want each change before its transition", step, heard)
				}
			}
		}
		if changes != n || len(heard) == 0 {
			t.Errorf("%s: %v, want %d changes", step, heard, n)
		}
		heard = nil
	}
	if err := w.OpenOwnWindow(t.Context(), 180*time.Second); err != nil {
		t.Fatal(err)
	}
	want("the node's own window", 0)
	if err := w.OpenWindow(t.Context(), core.OpenWindowParams{Kind: core.WindowKindBasic, CommissioningTimeoutSeconds: 180, AdminFabricIndex: 3, AdminVendorID: 0xFFF1}); err != nil {
		t.Fatal(err)
	}
	want("an administrator's in its place", 1)
	w.FabricRemoved(3)
	want("its fabric removed", 1)
	if err := w.RevokeWindow(t.Context()); err != nil {
		t.Fatal(err)
	}
	want("revoked", 1)
	stop()
	if err := w.OpenWindow(t.Context(), core.OpenWindowParams{Kind: core.WindowKindBasic, CommissioningTimeoutSeconds: 180}); err != nil {
		t.Fatal(err)
	}
	want("after the stop", 0)
}
