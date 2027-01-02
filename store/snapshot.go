// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrSnapshotTarget is the error of a [Snapshot] whose path names the
// database file it copies or one of its companions (its -wal, -shm or
// -journal): the rename would replace the live store, or plant a file
// SQLite reads as the store's log or journal, under the connections that
// write to it.
var ErrSnapshotTarget = errors.New("store: the snapshot path is the database's own file or one of its companions")

// tmpInfix joins a snapshot path's base name and the random suffix of
// its temporary file.
const tmpInfix = ".tmp-"

// Snapshot writes a consistent copy of the SQLite database db to path,
// for a hot backup of a running store: the file at path, once Snapshot
// returns nil, is the whole database as of one moment, marked as a copy (the
// setting "store.start", by which store/backup knows one that was put in a
// store's place by hand) — every matter_*
// table and every other table on the handle (the endpoint numbers of
// endpoint/sqlitestore, a controller's node registry) — and opens as a
// store like the original. Sealed rows stay sealed: the copy holds the
// bytes the store wrote, its seal canary included, so it opens only with
// the sealer the database was sealed with ([NewSealed]). [Restore] puts it
// in a store's place.
//
// The copy is SQLite's VACUUM INTO, run on one connection of db's pool:
// one read transaction. A writer on the same file does not fail because
// of it as long as every connection of the pool waits on a lock — a busy
// timeout on each one ([OpenSQLite] sets 5 s) — and the pool has a
// connection for the writer beside the snapshot's (a handle limited to
// one open connection makes the writer wait for the pool instead, until
// its ctx ends): under the write-ahead log the writer commits while the
// snapshot reads, and in a rollback-journal mode its commit waits for the
// read to end under the busy timeout — the snapshot of a store of a
// node's size ends well inside it (TestSnapshotWritersDoNotFail). The
// writer's wait is bounded by that timeout, so in a rollback-journal
// mode snapshots taken back to back without a gap can keep a writer past
// it on a loaded machine (measured: SQLITE_BUSY under make race); a
// backup takes one. VACUUM
// INTO writes the database rebuilt, without its free pages, so the copy
// holds no bytes of rows deleted before it — those of a factory reset's
// erase or of a sealing's clear values among them ([Store.Erase],
// [Scrub]). It needs SQLite 3.27.0 or later; the module's driver embeds
// 3.54.1 (modernc.org/sqlite v1.64.0, measured with sqlite_version()).
//
// The file appears at path atomically: the copy is written to a
// temporary file beside it (path's base name, ".tmp-" and a random
// suffix, created owner-only, 0600, as it holds the store's keys), synced,
// renamed onto path — an existing file there is replaced — and the
// directory synced, so a reader of path sees the former file or the whole
// copy, never part of it. A failure before the rename, a ctx that ends
// during the copy among them, removes the temporary file and leaves path
// as it was. A failure of the directory's sync comes after the rename:
// the copy is then at path, complete and synced, and only its directory
// entry may not have reached the disk. Temporary files of path that an
// earlier Snapshot left behind when its process died are removed before
// the copy starts, so one Snapshot of a path runs at a time. The
// directory must exist. A path that names db's own file or one of its
// companions — through a symbolic link or a relative path too — is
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
	removeLeftovers(path)
	tmp, err := createTemp(path)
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
		_ = os.Remove(name) // after the rename there is nothing to remove
		return err
	}
	return nil
}

// createTemp creates a temporary file beside path, of the names removeLeftovers
// removes.
func createTemp(path string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(path), filepath.Base(path)+tmpInfix+"*")
}

// removeLeftovers removes the temporary files of path an earlier
// [Snapshot] or [Restore] left behind: the names os.CreateTemp gives for
// path's pattern, its base name, ".tmp-" and a decimal suffix, and the
// companions SQLite keeps beside one while it writes. Anything else in the directory stays.
func removeLeftovers(path string) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // CreateTemp reports the directory
	}
	for _, e := range entries {
		if temporaryOf(e.Name(), base) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeSnapshot copies the database into the empty file name, syncs it,
// marks it as a copy, renames it onto path and syncs the directory.
func writeSnapshot(ctx context.Context, conn *sql.Conn, name, path string) error {
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, name); err != nil {
		return fmt.Errorf("store: snapshot: vacuum into: %w", err)
	}
	if err := markCopy(ctx, name); err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := syncPath(name, os.O_RDWR); err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("store: snapshot: %w", err)
	}
	if err := syncDir(path); err != nil {
		return fmt.Errorf("store: snapshot: the copy is at the path, the sync of its directory failed: %w", err)
	}
	return nil
}

// ownSuffixes are the names no snapshot may take: the database file's own,
// SQLite's companions of it, and the name a decided [Restore] waits under,
// which the next open would put in the store's place.
var ownSuffixes = append([]string{"", restorePendingSuffix}, sqliteCompanions...)

// refuseOwnFile returns [ErrSnapshotTarget] when path names the main
// database file of conn (PRAGMA database_list) or one of its companions:
// the same file, for a path that exists (a symbolic link to it included),
// or the same name in the same directory once both are made absolute and
// their directories' symbolic links resolved, for a companion that does
// not exist yet. The names are compared case-insensitively, as a
// case-insensitive file system resolves them. An in-memory database has
// no file.
func refuseOwnFile(ctx context.Context, conn *sql.Conn, path string) error {
	var (
		seq        int
		schema, fn string
	)
	if err := conn.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &schema, &fn); err != nil {
		return fmt.Errorf("store: snapshot: database list: %w", err)
	}
	if fn == "" {
		return nil
	}
	target, statErr := os.Stat(path)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("store: snapshot: %w", statErr)
	}
	canonTarget, targetOK := canonical(path)
	for _, suffix := range ownSuffixes {
		own := fn + suffix
		if statErr == nil {
			if fi, err := os.Stat(own); err == nil && os.SameFile(fi, target) {
				return fmt.Errorf("%w: %s", ErrSnapshotTarget, path)
			}
		}
		if c, ok := canonical(own); ok && targetOK && strings.EqualFold(c, canonTarget) {
			return fmt.Errorf("%w: %s", ErrSnapshotTarget, path)
		}
	}
	return nil
}

// canonical is p made absolute with its directory's symbolic links
// resolved; false when the directory does not resolve.
func canonical(p string) (string, bool) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", false
	}
	return filepath.Join(dir, filepath.Base(abs)), true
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
