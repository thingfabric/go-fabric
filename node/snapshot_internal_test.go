// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// TestSnapshotStoreHoldsOffStop (#763): a Stop that comes while a
// snapshot of a StorePath node copies waits for it — the snapshot holds
// the lifecycle slot — and closes the store only after the copy: both
// return nil, and Stop returns after the snapshot. The copy is held in
// place by another connection's exclusive transaction on the file, which
// its read waits for under the busy timeout.
func TestSnapshotStoreHoldsOffStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS = MDNSAdvertiser{Advertiser: mdns.NewNoop()}
	n, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	holder, err := store.OpenSQLite(cfg.Store.spec().Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}

	var snapshotted atomic.Bool
	snapDone := make(chan error, 1)
	go func() {
		err := n.SnapshotStore(ctx, filepath.Join(t.TempDir(), "node.snapshot"))
		snapshotted.Store(true)
		snapDone <- err
	}()
	for len(n.lifecycle) == 0 { // the snapshot holds the slot
		runtime.Gosched()
	}
	stopDone := make(chan bool, 1)
	stopErr := make(chan error, 1)
	go func() {
		err := n.Stop(ctx)
		stopDone <- snapshotted.Load()
		stopErr <- err
	}()
	for range 1000 {
		runtime.Gosched()
	}
	select {
	case <-stopDone:
		t.Fatal("Stop returned while the snapshot held the slot")
	default:
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err := <-snapDone; err != nil {
		t.Errorf("SnapshotStore beside a Stop: %v", err)
	}
	if after := <-stopDone; !after {
		t.Error("Stop returned before the snapshot")
	}
	if err := <-stopErr; err != nil {
		t.Errorf("Stop beside a snapshot: %v", err)
	}
}
