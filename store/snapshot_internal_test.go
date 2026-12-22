// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteSnapshotFailures (#763): VACUUM INTO refuses a file that holds
// anything, and the sync of a file that does not exist fails — the two
// steps of writeSnapshot before the rename, whose errors Snapshot answers
// by removing its temporary file.
func TestWriteSnapshotFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	db, err := OpenSQLite(filepath.Join(dir, "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	full := filepath.Join(dir, "full")
	if err := os.WriteFile(full, []byte("not empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshot(ctx, conn, full, filepath.Join(dir, "backup.db")); err == nil {
		t.Error("writeSnapshot into a file that holds bytes: no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "backup.db")); !os.IsNotExist(err) {
		t.Errorf("backup.db after the failed copy: %v, want none", err)
	}
	if err := syncPath(filepath.Join(dir, "missing"), os.O_RDWR); err == nil {
		t.Error("syncPath of a missing file: no error")
	}
}
