// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// openSnapshot opens the snapshot at path as a store database, with the
// schema applied (a no-op on a copy that has it), closed at cleanup.
func openSnapshot(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(t.Context(), db); err != nil {
		t.Fatalf("apply on the snapshot: %v", err)
	}
	return db
}

// tmpFiles names the files of dir a snapshot left behind (".tmp-").
func tmpFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			left = append(left, e.Name())
		}
	}
	return left
}

// TestSnapshotOpensAsStore (#763): the snapshot of a store opens as a
// store with its rows, replaces a file at the path, is owner-only and
// leaves no temporary file.
func TestSnapshotOpensAsStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openFileDB(t, t.TempDir())
	s := store.New(db)
	for seed := byte(1); seed <= 3; seed++ {
		if _, err := s.AddFabric(ctx, newFabricRecord(0, seed)); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.db")
	if err := os.WriteFile(path, []byte("an older backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Snapshot(ctx, db, path); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("snapshot mode = %v, want 0600", perm)
	}
	got, err := store.New(openSnapshot(t, path)).ListFabrics(ctx)
	if err != nil || len(got) != 3 {
		t.Fatalf("ListFabrics on the snapshot = %d fabrics, %v; want 3", len(got), err)
	}
	for i, f := range got {
		if want := fmt.Sprintf("fabric-%d", i+1); f.Label != want {
			t.Errorf("fabric %d label = %q, want %q", f.FabricIndex, f.Label, want)
		}
	}
	if left := tmpFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// TestSnapshotWritersDoNotFail (#763): writers that run while snapshots
// are taken — fabrics added, a label rewritten — never fail, under the
// write-ahead log and in the default rollback-journal mode, and every
// snapshot opens with a fabric count some moment of the run had.
func TestSnapshotWritersDoNotFail(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"wal", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var pragmas []string
			if mode == "wal" {
				pragmas = append(pragmas, walMode)
			}
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "matter.db"), pragmas...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := store.Apply(ctx, db); err != nil {
				t.Fatal(err)
			}
			s := store.New(db)
			first, err := s.AddFabric(ctx, newFabricRecord(0, 0))
			if err != nil {
				t.Fatal(err)
			}
			const fabrics = 60
			var (
				wg   sync.WaitGroup
				mu   sync.Mutex
				errs []error
			)
			fail := func(err error) {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
			stop := make(chan struct{})
			wg.Add(2)
			go func() {
				defer wg.Done()
				defer close(stop)
				for seed := byte(1); seed <= fabrics; seed++ {
					if _, err := s.AddFabric(ctx, newFabricRecord(0, seed)); err != nil {
						fail(fmt.Errorf("AddFabric %d: %w", seed, err))
						return
					}
				}
			}()
			go func() {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					if err := s.UpdateFabricLabel(ctx, first, fmt.Sprintf("label-%d", i)); err != nil {
						fail(fmt.Errorf("UpdateFabricLabel: %w", err))
						return
					}
				}
			}()
			dir := t.TempDir()
			var snaps []string
			for i := 0; ; i++ {
				path := filepath.Join(dir, fmt.Sprintf("snap-%d.db", i))
				if err := store.Snapshot(ctx, db, path); err != nil {
					fail(fmt.Errorf("Snapshot %d: %w", i, err))
					break
				}
				snaps = append(snaps, path)
				done := false
				select {
				case <-stop:
					done = true
				default:
				}
				if done {
					break
				}
			}
			wg.Wait()
			if len(errs) > 0 {
				t.Fatalf("errors during the snapshots: %v", errors.Join(errs...))
			}
			for _, path := range snaps {
				got, err := store.New(openSnapshot(t, path)).ListFabrics(ctx)
				if err != nil || len(got) < 1 || len(got) > fabrics+1 {
					t.Errorf("%s: ListFabrics = %d, %v; want 1..%d", filepath.Base(path), len(got), err, fabrics+1)
				}
			}
			t.Logf("%d snapshots during %d fabric writes", len(snaps), fabrics)
		})
	}
}

// TestSnapshotSealedStaysSealed (#763): the snapshot of a sealed store
// holds no clear secret, reads every secret back under the same sealer,
// and refuses another sealer (store.ErrUnseal) and a store without one
// (store.ErrNoSealer).
func TestSnapshotSealedStaysSealed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openFileDB(t, t.TempDir())
	s, err := store.NewSealed(ctx, db, testSealer(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	w := writeSecrets(t, s)
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.db")
	if err := store.Snapshot(ctx, db, path); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if hits := clearSecretsIn(t, dir, w.secrets); len(hits) > 0 {
		t.Errorf("clear secrets in the snapshot: %v", hits)
	}
	snap := openSnapshot(t, path)
	if _, err := store.NewSealed(ctx, snap, testSealer(t, 2)); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("NewSealed under another sealer = %v, want ErrUnseal", err)
	}
	if _, err := store.New(snap).GetIdentity(ctx, w.fabric); !errors.Is(err, store.ErrNoSealer) {
		t.Errorf("GetIdentity without a sealer = %v, want ErrNoSealer", err)
	}
	same, err := store.NewSealed(ctx, snap, testSealer(t, 1))
	if err != nil {
		t.Fatalf("NewSealed under the same sealer: %v", err)
	}
	checkSecretsRead(t, same, w)
}

// TestSnapshotHoldsNoDeletedRow (#763): VACUUM INTO writes the database
// without its free pages, so a removed fabric's key, which the delete
// left in the store's file, is not in its snapshot.
func TestSnapshotHoldsNoDeletedRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	liveDir := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(liveDir, "matter.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	s := store.New(db)
	keep, err := s.AddFabric(ctx, newFabricRecord(0, 1))
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.AddFabric(ctx, newFabricRecord(0, 2))
	if err != nil {
		t.Fatal(err)
	}
	key := randomSecret(32)
	if err := s.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: gone, PrivateKey: key, NOC: []byte{1}, IPK: randomSecret(16)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveFabric(ctx, gone); err != nil {
		t.Fatal(err)
	}
	// The control: the delete left the key's bytes in the store's file.
	if files := filesHolding(t, liveDir, string(key)); len(files) == 0 {
		t.Fatal("the removed fabric's key is not in the store's file: the test proves nothing")
	}
	dir := t.TempDir()
	if err := store.Snapshot(ctx, db, filepath.Join(dir, "backup.db")); err != nil {
		t.Fatal(err)
	}
	if files := filesHolding(t, dir, string(key)); len(files) > 0 {
		t.Errorf("the removed fabric's key is in %v", files)
	}
	if got, err := store.New(openSnapshot(t, filepath.Join(dir, "backup.db"))).ListFabrics(ctx); err != nil || len(got) != 1 || got[0].FabricIndex != keep {
		t.Errorf("ListFabrics on the snapshot = %+v, %v; want fabric %d", got, err, keep)
	}
}

// TestSnapshotErrors (#763): a ctx that ended, a directory that does not
// exist, a closed handle and the database's own file each fail, leave no
// temporary file and leave the path as it was.
func TestSnapshotErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	liveDir := t.TempDir()
	live := filepath.Join(liveDir, "matter.db")
	db, err := store.OpenSQLite(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.db")
	if err := os.WriteFile(path, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.Snapshot(cancelled, db, path); !errors.Is(err, context.Canceled) {
		t.Errorf("Snapshot under a cancelled ctx = %v, want context.Canceled", err)
	}
	if err := store.Snapshot(ctx, db, filepath.Join(dir, "missing", "backup.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Snapshot into a missing directory = %v, want ErrNotExist", err)
	}
	if err := store.Snapshot(ctx, db, live); !errors.Is(err, store.ErrSnapshotTarget) {
		t.Errorf("Snapshot onto the live file = %v, want ErrSnapshotTarget", err)
	}
	if err := store.Snapshot(ctx, db, filepath.Join(liveDir, ".", "matter.db")); !errors.Is(err, store.ErrSnapshotTarget) {
		t.Errorf("Snapshot onto the live file by another name = %v, want ErrSnapshotTarget", err)
	}
	closed, err := store.OpenSQLite(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	if err := store.Snapshot(ctx, closed, path); err == nil || !strings.Contains(err.Error(), "database is closed") {
		t.Errorf("Snapshot of a closed handle = %v, want sql: database is closed", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "kept" {
		t.Errorf("the path after the failures = %q, %v; want it as it was", b, err)
	}
	if left := tmpFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if left := tmpFiles(t, liveDir); len(left) != 0 {
		t.Errorf("temporary files left beside the store: %v", left)
	}
}

// TestSnapshotTargetPaths (#763): a path whose rename fails (an existing
// directory) leaves no temporary file, a path that cannot be stated (under
// a file) fails before the copy, and an in-memory database, which has no
// file of its own, replaces an existing file at the path.
func TestSnapshotTargetPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openFileDB(t, t.TempDir())
	dir := t.TempDir()
	occupied := filepath.Join(dir, "occupied")
	if err := os.MkdirAll(filepath.Join(occupied, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.Snapshot(ctx, db, occupied); err == nil {
		t.Error("Snapshot onto a directory: no error")
	}
	if left := tmpFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Snapshot(ctx, db, filepath.Join(file, "backup.db")); err == nil {
		t.Error("Snapshot under a file: no error")
	}

	mem, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mem.Close() })
	mem.SetMaxOpenConns(1) // one connection: one in-memory database
	if _, err := mem.ExecContext(ctx, `CREATE TABLE t(x); INSERT INTO t VALUES (42)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Snapshot(ctx, mem, file); err != nil {
		t.Fatalf("Snapshot of an in-memory database: %v", err)
	}
	copied, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = copied.Close() })
	var x int
	if err := copied.QueryRowContext(ctx, `SELECT x FROM t`).Scan(&x); err != nil || x != 42 {
		t.Errorf("the in-memory database's copy: %d, %v; want 42", x, err)
	}
}
