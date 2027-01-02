// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/store"
)

// TestNewSealedLeavesNoCodeForgottenBefore: the first NewSealed scrubs the
// file also when no value is in clear, so the onboarding code of a node
// forgotten before the sealing is in none of its files.
func TestNewSealedLeavesNoCodeForgottenBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(dir, "controller.db"), "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sqlstore.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	code := []byte("the forgotten node's onboarding code")
	holding := func() (hits []string) {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(dir, f.Name())) //nolint:gosec // the test's own temp directory
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(b, code) {
				hits = append(hits, f.Name())
			}
		}
		return hits
	}
	s := sqlstore.New(db)
	if err := s.SaveEntries(ctx, "n", entries{codeEntry: {0: code}}); err != nil {
		t.Fatal(err)
	}
	if err := s.EraseNode(ctx, "n"); err != nil {
		t.Fatal(err)
	}
	if len(holding()) == 0 {
		t.Fatal("no file holds the forgotten code: the test shows nothing")
	}
	sealed, err := sqlstore.NewSealed(ctx, db, sealerOf(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	if owed, err := sealed.ScrubOwed(ctx); err != nil || owed {
		t.Errorf("ScrubOwed = %v, %v; want false", owed, err)
	}
	if hits := holding(); len(hits) > 0 {
		t.Errorf("the code forgotten before the sealing is still in %v", hits)
	}
}
