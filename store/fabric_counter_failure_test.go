// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestAddFabricFailsWithItsIndexCounter: the counter that keeps a freed index
// from being handed out again at once is written in the fabric's own
// transaction. A counter that cannot be written fails the call, and no fabric
// is stored whose index the next one could get too early.
func TestAddFabricFailsWithItsIndexCounter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestDB(t)
	for _, on := range []string{"INSERT", "UPDATE"} {
		if _, err := db.ExecContext(ctx, `CREATE TRIGGER refuse_`+on+` BEFORE `+on+` ON matter_metadata
			WHEN new.key = 'next_fabric_index' AND new.value <> 1
			BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
			t.Fatal(err)
		}
	}
	s := store.New(db)
	if _, err := s.AddFabric(ctx, store.FabricRecord{FabricID: 1, NodeID: 1, RootPublicKey: uncompressedP256Fixture(1), RootCert: []byte{1}, VendorID: 0xFFF1}); err == nil {
		t.Error("AddFabric whose counter was refused succeeded")
	}
	recs, err := s.ListFabrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Errorf("%d fabrics after the refused counter, want none", len(recs))
	}
}
