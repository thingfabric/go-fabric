// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// ErrSnapshotTarget is the error of a [Snapshot] whose path names the
// database file it copies: the rename would replace the live store with
// its copy under the connections that write to it.
var ErrSnapshotTarget = errors.New("store: the snapshot path is the database's own file")

// Snapshot writes a consistent copy of the SQLite database db to path,
// for a hot backup of a running store: the file at path, once Snapshot
// returns nil, is the whole database as of one moment — every matter_*
// table and every other table on the handle (the endpoint numbers of
// endpoint/sqlitestore, a controller's node registry) — and opens as a
// store like the original. Sealed rows stay sealed: the copy holds the
// bytes the store wrote, its seal canary included, so it opens only with
// the sealer the database was sealed with ([NewSealed]).
//
// The copy is SQLite's VACUUM INTO, run on one connection of db's pool:
// one read transaction. A writer on the same file does not fail because
// of it: under the write-ahead log it commits while the snapshot reads,
// and in a rollback-journal mode its commit waits for the read to end
// under the connection's busy timeout ([OpenSQLite] sets 5 s) — the
// snapshot of a store of a node's size ends well inside it
// (TestSnapshotWritersDoNotFail). VACUUM INTO writes the database
// rebuilt, without its free pages, so the copy holds no bytes of rows
// deleted before it — those of a factory reset's erase or of a sealing's
// clear values among them ([Store.Erase], [Scrub]). It needs SQLite
// 3.27.0 or later; the module's driver embeds 3.54.1 (modernc.org/sqlite
// v1.64.0, measured with sqlite_version()).
//
// The file appears at path atomically: the copy is written to a
// temporary file beside it (path's base name, ".tmp-" and a random
// suffix, created owner-only, 0600, as it holds the store's keys), synced,
// renamed onto path — an existing file there is replaced — and the
// directory synced, so a reader of path sees the former file or the whole
// copy, never part of it. A failure, a ctx that ends during the copy
// among them, removes the temporary file and leaves path as it was. The
// directory must exist. A path that names db's own file is
// [ErrSnapshotTarget].
//
// Snapshot reads only; db stays the caller's. A handle that does not
// open a connection — closed, say — is the error of database/sql.
func Snapshot(ctx context.Context, db *sql.DB, path string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if err := refuseOwnFile(ctx, conn, path); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	name := tmp.Name()
	// VACUUM INTO writes into an empty file it finds; it refuses one
	// that holds anything.
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := writeSnapshot(ctx, conn, name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// writeSnapshot copies the database into the empty file name, syncs it,
// renames it onto path and syncs the directory.
func writeSnapshot(ctx context.Context, conn *sql.Conn, name, path string) error {
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, name); err != nil {
		return fmt.Errorf("store: snapshot: vacuum into: %w", err)
	}
	if err := syncPath(name, os.O_RDWR); err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	// Windows does not sync a directory handle; its rename is the step.
	if runtime.GOOS == "windows" {
		return nil
	}
	if err := syncPath(filepath.Dir(path), os.O_RDONLY); err != nil {
		// The copy is at path; only its directory entry may not have
		// reached the disk yet.
		return fmt.Errorf("store: snapshot: sync the directory: %w", err)
	}
	return nil
}

// refuseOwnFile returns [ErrSnapshotTarget] when path names the main
// database file of conn (PRAGMA database_list); a path that does not
// exist yet names no database.
func refuseOwnFile(ctx context.Context, conn *sql.Conn, path string) error {
	target, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	var (
		seq        int
		schema, fn string
	)
	if err := conn.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &schema, &fn); err != nil {
		return fmt.Errorf("store: snapshot: database list: %w", err)
	}
	if fn == "" { // an in-memory or temporary database has no file
		return nil
	}
	if own, err := os.Stat(fn); err == nil && os.SameFile(own, target) {
		return fmt.Errorf("%w: %s", ErrSnapshotTarget, path)
	}
	return nil
}

// syncPath flushes the file or directory name to the disk, opened with
// flag: read-write for the copy (Windows syncs a file only through a
// handle that can write), read-only for its directory, so the rename in
// it survives a crash.
func syncPath(name string, flag int) error {
	f, err := os.OpenFile(name, flag, 0) //nolint:gosec // the snapshot's own file and directory
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
