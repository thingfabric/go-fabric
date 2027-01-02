// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// The registry says itself whether its file gives the nodes' secrets away.
func TestTheRegistryTellsWhetherItIsSealed(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	want := func(when string, state storeseam.SecretState) {
		t.Helper()
		if got, err := secretState(t.Context(), db); err != nil || got != state {
			t.Errorf("%s: state %d, %v, want %d", when, got, err, state)
		}
	}
	want("no registry", storeseam.SecretNone)
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	want("no sealer", storeseam.SecretClear)
	sealer, err := store.NewAESGCMSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSealed(t.Context(), db, sealer); err != nil {
		t.Fatal(err)
	}
	want("sealed", storeseam.SecretSafe)
	if _, err := db.Exec(`INSERT INTO matter_client_metadata (key, value) VALUES (?, 1)`, metadataKeySealScrubOwed); err != nil {
		t.Fatal(err)
	}
	want("its scrub owed", storeseam.SecretScrubOwed)
}

// The registry says itself whether the next start migrates it.
func TestTheRegistryTellsWhetherItIsDue(t *testing.T) {
	t.Parallel()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if there, _, due, err := schemaState(t.Context(), db); err != nil || there || due {
		t.Errorf("no registry: there %v, due %v, %v", there, due, err)
	}
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	if there, version, due, err := schemaState(t.Context(), db); err != nil || !there || due || version != SchemaVersion {
		t.Errorf("current: there %v, version %d, due %v, %v", there, version, due, err)
	}
}
