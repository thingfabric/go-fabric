// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// TestARefusedRollbackLandsWhileTheNodeRuns: a fabric whose commissioning was not
// completed, and which the store did not let go of at the fail-safe's end, goes once
// the store takes writes again, without a restart or another commissioning.
func TestARefusedRollbackLandsWhileTheNodeRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	n, fake, committed := commissionedKeeperNode(t, mdns.NewNoop())
	db, err := store.OpenSQLite(n.cfg.Store.(StorePath).Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER refuse_removal BEFORE DELETE ON matter_fabrics BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := n.root.failSafe.ArmFailSafeFor(ctx, 5, 0); err != nil {
		t.Fatal(err)
	}
	pending, err := n.st.AddFabric(ctx, store.FabricRecord{FabricID: 9, NodeID: 3, VendorID: 0xFFF1, RootPublicKey: slices.Repeat([]byte{4}, 65), Pending: store.FabricPendingAdd})
	if err != nil {
		t.Fatal(err)
	}
	held := func() (ids []int) {
		rows, err := n.st.ListFabrics(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			ids = append(ids, int(rows[i].FabricIndex))
		}
		return ids
	}
	after := func(limit time.Duration, want ...int) bool {
		for range int(limit / time.Second) {
			fake.Advance(time.Second)
			fake.Yield()
			if slices.Equal(held(), want) {
				return true
			}
		}
		return false
	}
	if after(30*time.Second, int(committed)) {
		t.Fatal("the store let go of the fabric although it refuses that")
	}
	if got := held(); !slices.Equal(got, []int{int(committed), int(pending)}) {
		t.Fatalf("fabrics %v", got)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER refuse_removal`); err != nil {
		t.Fatal(err)
	}
	if !after(6*time.Minute, int(committed)) {
		t.Errorf("fabrics %v, want the committed one alone", held())
	}
}
