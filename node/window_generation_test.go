// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestWindowSnapshotGeneration: WindowSnapshot.Generation names the window
// the snapshot describes (issue #657). It moves on every open — the boot
// window, a restart of the own window, a basic window, the reopen after
// the basic window closes, an administrator's window — and on nothing else:
// a read and a revoke without a following open leave it, and with no window
// open it names the last one. On a clock that does not move, the restart's
// OpenedAt equals the window it replaced while its Generation differs.
func TestWindowSnapshotGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.Clock = clocktest.New(time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)) // never advanced
	seen := make(chan node.WindowSnapshot, 16)
	cfg.Observers.OnWindowTransition = func(_ context.Context, s node.WindowSnapshot) { seen <- s }
	n := newNode(t, cfg)
	if g := n.Window().Generation; g != 0 {
		t.Fatalf("Generation before the first window = %d, want 0", g)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	boot := n.Window()
	if !boot.Open || boot.Generation == 0 {
		t.Fatalf("boot window %+v, want open with a generation", boot)
	}
	if observed := <-seen; observed.Generation != boot.Generation {
		t.Errorf("observer saw generation %d, Window returns %d", observed.Generation, boot.Generation)
	}
	if again := n.Window(); again.Generation != boot.Generation {
		t.Errorf("a read moved the generation: %d, then %d", boot.Generation, again.Generation)
	}

	last := boot
	step := func(name string, act func() error) node.WindowSnapshot {
		t.Helper()
		if err := act(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w := n.Window()
		if w.Generation <= last.Generation {
			t.Errorf("%s: generation %d, want above %d", name, w.Generation, last.Generation)
		}
		last = w
		return w
	}
	win := n.Bridge().CommissioningWindow()

	restart := step("a restart of the own window", func() error { return win.OpenOwnWindow(ctx, time.Hour) })
	if !restart.Open || !restart.Own || !restart.OpenedAt.Equal(boot.OpenedAt) {
		t.Errorf("restart %+v, want the own window opened at the boot window's instant %v", restart, boot.OpenedAt)
	}
	creds, err := node.NewWindowCredentials(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	step("a basic window", func() error { return n.OpenBasicWindow(ctx, creds) })
	// The node has no fabric: its own window reopens once the basic one
	// closes (reopenIfDecommissioned).
	reopen := step("the reopen after the basic window", func() error { return win.RevokeWindow(ctx) })
	if reopen.Kind != node.WindowOwn {
		t.Fatalf("after the basic window: %+v, want the own window back", reopen)
	}
	if err := win.RevokeWindow(ctx); err != nil {
		t.Fatal(err)
	}
	if closed := n.Window(); closed.Open || closed.Generation != reopen.Generation {
		t.Errorf("after a revoke without an open: %+v, want closed with the last generation %d", closed, reopen.Generation)
	}
	admin := step("an administrator's window", func() error {
		return win.OpenWindow(ctx, core.OpenWindowParams{CommissioningTimeoutSeconds: 180, Kind: core.WindowKindBasic, IsUncommissioned: true})
	})
	if admin.Own {
		t.Errorf("administrator's window %+v reads as the own one", admin)
	}

	// Every transition's snapshot carries the generation Window returned
	// right after it.
	var observed node.WindowSnapshot
	for len(seen) > 0 {
		observed = <-seen
	}
	if observed.Generation != admin.Generation {
		t.Errorf("last observed generation %d, Window returns %d", observed.Generation, admin.Generation)
	}
}

// TestWindowGenerationSurvivesAFailedPASE: a commissioning attempt that
// fails PASE leaves the window it ran against — and its generation — as
// it was.
func TestWindowGenerationSurvivesAFailedPASE(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	u := site.UncommissionedPair(fabrictest.PairOptions{})
	n := u.Device.Node()
	before := n.Window()
	if !before.Open {
		t.Fatalf("an uncommissioned node's window %+v, want open", before)
	}
	ctx := observeContext(t)
	if _, err := u.Controller.Commission(ctx, u.Device, fabrictest.CommissionOptions{Edit: func(o *commissioner.Options) {
		o.Passcode = 11223344
	}}); err == nil {
		t.Fatal("a commissioning with the wrong passcode succeeded")
	}
	if after := n.Window(); !after.Open || after.Generation != before.Generation {
		t.Errorf("after a failed PASE: %+v, want the window of generation %d still open", after, before.Generation)
	}
}
