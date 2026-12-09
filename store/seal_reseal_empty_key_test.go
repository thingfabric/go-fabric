// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store_test

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestResealCarriesAnEmptyOperationalKey is review W2 N1: the empty key a
// host's operational keystore leaves in the identity row is sealed, and
// Reseal carries it to the new key as an empty value — committed, as the
// live key of a pending update and as its prior key — where it failed
// private_key NOT NULL; a 32-byte key beside it is carried unchanged, and
// a rollback after the reseal brings the prior key back.
func TestResealCarriesAnEmptyOperationalKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openFileDB(t, t.TempDir())
	old, next := testSealer(t, 5), testSealer(t, 6)
	s, err := store.NewSealed(ctx, db, old)
	if err != nil {
		t.Fatal(err)
	}
	key := randomSecret(32)
	type row struct {
		idx           datatype.FabricIndex
		live, prior   []byte
		pendingUpdate bool
	}
	add := func(n byte, k []byte) datatype.FabricIndex {
		t.Helper()
		idx, err := s.AddFabric(ctx, newFabricRecord(0, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: idx, NOC: []byte{1}, PrivateKey: k, IPK: randomSecret(16)}); err != nil {
			t.Fatal(err)
		}
		if err := s.CommitFabric(ctx, idx); err != nil {
			t.Fatal(err)
		}
		return idx
	}
	update := func(idx datatype.FabricIndex, k []byte) {
		t.Helper()
		if err := s.UpdateFabricCredentials(ctx, idx, store.FabricCredentials{NOC: []byte{2}, PrivateKey: k, NodeID: 9}); err != nil {
			t.Fatal(err)
		}
	}
	rows := []row{
		{idx: add(1, []byte{}), live: []byte{}},
		{idx: add(2, key), live: key},
	}
	emptyToEmpty := add(3, []byte{})
	update(emptyToEmpty, []byte{})
	keyToEmpty := add(4, key)
	update(keyToEmpty, []byte{})
	emptyToKey := add(5, []byte{})
	update(emptyToKey, key)
	rows = append(rows,
		row{idx: emptyToEmpty, live: []byte{}, prior: []byte{}, pendingUpdate: true},
		row{idx: keyToEmpty, live: []byte{}, prior: key, pendingUpdate: true},
		row{idx: emptyToKey, live: key, prior: []byte{}, pendingUpdate: true},
	)

	if err := store.Reseal(ctx, db, old, next); err != nil {
		t.Fatalf("Reseal with empty operational keys: %v", err)
	}
	s2, err := store.NewSealed(ctx, db, next)
	if err != nil {
		t.Fatalf("NewSealed under the new key: %v", err)
	}
	for _, r := range rows {
		id, err := s2.GetIdentity(ctx, r.idx)
		if err != nil || !bytes.Equal(id.PrivateKey, r.live) {
			t.Fatalf("fabric %d after Reseal: key %x, %v; want %x", r.idx, id.PrivateKey, err, r.live)
		}
		if !r.pendingUpdate {
			continue
		}
		if _, err := s2.RollbackFabric(ctx, r.idx); err != nil {
			t.Fatalf("fabric %d: rollback after Reseal: %v", r.idx, err)
		}
		if id, err := s2.GetIdentity(ctx, r.idx); err != nil || !bytes.Equal(id.PrivateKey, r.prior) {
			t.Fatalf("fabric %d after the rollback: key %x, %v; want %x", r.idx, id.PrivateKey, err, r.prior)
		}
	}
}
