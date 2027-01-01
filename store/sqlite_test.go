// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// OpenSQLite builds the file: URI with net/url: a path holding '#' and '?'
// opens that very file, and the pragmas still reach every connection
// (concatenated, the '#' or '?' ended the file name and dropped
// foreign_keys without an error).
func TestOpenSQLiteEscapesThePath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "iter#02", "a?b")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "store#1?x=y.db")
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the database is not at the path it was opened with: %v", err)
	}
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d (%v), want 1", fk, err)
	}
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q (%v), want wal", mode, err)
	}
}

// A relative path opens the file relative to the working directory: the
// URI carries no authority (file:rel.db, not file://rel.db, which SQLite
// refuses as an invalid authority).
func TestOpenSQLiteRelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	db, err := store.OpenSQLite("rel.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := os.Stat("rel.db"); err != nil {
		t.Fatalf("the database is not at the relative path: %v", err)
	}
}

// A store file OpenSQLite creates, and the -wal and -shm files SQLite
// creates beside it, are the owner's alone (0600): the file holds the
// operational keys unencrypted.
func TestOpenSQLiteCreatesTheFileOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.db")
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE t (x INTEGER); INSERT INTO t VALUES (1)"); err != nil {
		t.Fatalf("write: %v", err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s has mode %v, want no group or other access", filepath.Base(p), perm)
		}
	}
}

// A transaction that reads before it writes holds the write lock from its
// BEGIN, so a writer on another connection cannot slip in between its
// read and its write. Begun as a plain BEGIN it would start as a read
// transaction: the other writer commits, and SQLite then refuses the
// transaction's write with SQLITE_BUSY at once, busy_timeout or not
// (issue 778: a controller's client store failed a commissioning that
// way). The other connection runs with busy_timeout 0, so the test needs
// no clock: with the lock taken at BEGIN its write is refused at once,
// and the transaction's write and commit succeed.
func TestOpenSQLiteTransactionHoldsTheWriteLockFromItsBegin(t *testing.T) {
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "tx.db"), "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE t (k TEXT PRIMARY KEY, v INTEGER)"); err != nil {
		t.Fatal(err)
	}
	other, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if _, err := other.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := other.ExecContext(ctx, "INSERT INTO t(k, v) VALUES('other', 1)"); err == nil {
		t.Error("another connection wrote between the transaction's BEGIN and its commit")
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO t(k, v) VALUES('mine', ?)", n); err != nil {
		t.Fatalf("the transaction's write after its read: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if _, err := other.ExecContext(ctx, "INSERT INTO t(k, v) VALUES('other', 1)"); err != nil {
		t.Fatalf("the other connection's write after the commit: %v", err)
	}
}

// A read-only transaction takes no write lock: it begins beside an open
// write transaction and reads the last committed state.
func TestOpenSQLiteReadOnlyTransactionDoesNotWaitForAWriter(t *testing.T) {
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "ro.db"), "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(2)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, "CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	w, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Rollback() }()
	if _, err := w.ExecContext(ctx, "INSERT INTO t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	r, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("begin read-only beside a writer: %v", err)
	}
	defer func() { _ = r.Rollback() }()
	var n int
	if err := r.QueryRowContext(ctx, "SELECT COUNT(*) FROM t").Scan(&n); err != nil || n != 0 {
		t.Fatalf("read-only count = %d (%v), want 0 (the writer has not committed)", n, err)
	}
}

// A committed transaction is on the disk when its commit returns. In a
// rollback-journal mode the commit is the deletion of the journal, and only
// synchronous EXTRA (3) syncs the directory after it: under FULL a power cut
// can bring the journal's name back, and the next open rolls the transaction
// back. Under the write-ahead log EXTRA is FULL: the log is synced at each
// commit. A host's own value replaces the module's.
func TestOpenSQLiteSyncsTheJournalsDirectory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pragmas []string
		want    int
	}{
		{"rollback journal", nil, 3},
		{"write-ahead log", []string{"journal_mode(WAL)"}, 3},
		{"the caller's own", []string{"synchronous(OFF)"}, 0},
		{"the caller's own, first in the driver's order", []string{" Synchronous = 1"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "s.db"), tc.pragmas...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			// Two connections at once: the pragma is on each of the pool.
			for range 2 {
				conn, err := db.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
				var got int
				if err := conn.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != tc.want {
					t.Errorf("synchronous = %d, want %d", got, tc.want)
				}
			}
		})
	}
}
