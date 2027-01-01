// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	if err := store.Apply(t.Context(), db, nil); err != nil {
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
			if err := store.Apply(ctx, db, nil); err != nil {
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
			// progress paces the snapshots: the next one waits for
			// stride fabrics committed after the last. Snapshots back to
			// back hold a rollback-journal database's lock without a gap,
			// and SQLite's busy timeout is not fair to a writer waiting
			// behind them: under load (three race runs at once) a
			// single-statement write starved past its timeout, a test of
			// the scheduler rather than of the claim — a backup takes one
			// snapshot. In rollback mode the snapshots are therefore few
			// and spread, one per ten fabrics; under the write-ahead log,
			// where a snapshot does not block a writer, one per fabric.
			stride := byte(1)
			if mode == "rollback" {
				stride = 10
			}
			// One writer in rollback mode: two writers back to back
			// contend with each other for the database's lock, and
			// SQLite's busy timeout is not fair between them either —
			// under load one starved the other, which is no claim about
			// a snapshot. The writer that adds the fabrics rewrites the label after
			// each, so every write the claim names still runs while snapshots are
			// taken. Under the write-ahead log the label writer runs beside it.
			concurrentLabels := mode == "wal"
			progress := make(chan struct{}, 1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer close(stop)
				for seed := byte(1); seed <= fabrics; seed++ {
					if _, err := s.AddFabric(ctx, newFabricRecord(0, seed)); err != nil {
						fail(fmt.Errorf("AddFabric %d: %w", seed, err))
						return
					}
					if !concurrentLabels {
						if err := s.UpdateFabricLabel(ctx, first, fmt.Sprintf("label-%d", seed)); err != nil {
							fail(fmt.Errorf("UpdateFabricLabel: %w", err))
							return
						}
					}
					if seed%stride != 0 {
						continue
					}
					select {
					case progress <- struct{}{}:
					default:
					}
				}
			}()
			if concurrentLabels {
				wg.Go(func() {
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
				})
			}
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
				case <-progress:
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
	if err := store.Apply(ctx, db, nil); err != nil {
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
	if err := store.Apply(ctx, db, nil); err != nil {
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

// TestSnapshotRefusesCompanions (#763): the database's -wal, -shm and
// -journal are ErrSnapshotTarget whether they exist (WAL mode, the -wal
// and -shm are there) or not (the -journal of a WAL database), and so is
// the database reached through a symbolic link to it or to its directory.
func TestSnapshotRefusesCompanions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	liveDir := t.TempDir()
	live := filepath.Join(liveDir, "matter.db")
	db, err := store.OpenSQLite(live, walMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(live + "-wal"); err != nil {
		t.Fatalf("the -wal of the WAL database: %v", err)
	}
	links := t.TempDir()
	fileLink := filepath.Join(links, "link.db")
	dirLink := filepath.Join(links, "dir")
	if err := os.Symlink(live, fileLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(liveDir, dirLink); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		live + "-wal", live + "-shm", live + "-journal",
		fileLink, filepath.Join(dirLink, "matter.db"), filepath.Join(dirLink, "matter.db-journal"),
	} {
		if err := store.Snapshot(ctx, db, path); !errors.Is(err, store.ErrSnapshotTarget) {
			t.Errorf("Snapshot onto %s = %v, want ErrSnapshotTarget", path, err)
		}
	}
	if _, err := os.Stat(live + "-journal"); !os.IsNotExist(err) {
		t.Errorf("a -journal appeared beside the WAL database: %v", err)
	}
	if left := tmpFiles(t, liveDir); len(left) != 0 {
		t.Errorf("temporary files left beside the store: %v", left)
	}
	// A path in the linked directory that is no companion is copied.
	if err := store.Snapshot(ctx, db, filepath.Join(dirLink, "backup.snapshot")); err != nil {
		t.Errorf("Snapshot through the linked directory: %v", err)
	}
}

// TestSnapshotRelativePath (#763): a relative path is the store's own
// file or a companion when it names one from the working directory, and a
// relative backup path is written there. Not parallel: it changes the
// working directory.
func TestSnapshotRelativePath(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Chdir(dir)
	db, err := store.OpenSQLite("matter.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"matter.db", "./matter.db", "matter.db-journal", filepath.Join("..", filepath.Base(dir), "matter.db-wal")} {
		if err := store.Snapshot(ctx, db, path); !errors.Is(err, store.ErrSnapshotTarget) {
			t.Errorf("Snapshot onto %s = %v, want ErrSnapshotTarget", path, err)
		}
	}
	if err := store.Snapshot(ctx, db, "backup.snapshot"); err != nil {
		t.Fatalf("Snapshot to a relative path: %v", err)
	}
	if _, err := store.New(openSnapshot(t, filepath.Join(dir, "backup.snapshot"))).ListFabrics(ctx); err != nil {
		t.Errorf("the relative snapshot does not open: %v", err)
	}
}

// TestSnapshotRemovesLeftovers (#763): the temporary files of the path a
// process that died during a snapshot left behind, and the journals SQLite
// kept beside them, are removed by the next snapshot of the path; another path's, names that only look like one and
// a directory stay.
func TestSnapshotRemovesLeftovers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openFileDB(t, t.TempDir())
	dir := t.TempDir()
	for _, name := range []string{"backup.snapshot.tmp-123", "backup.snapshot.tmp-4567", "backup.snapshot.tmp-4567-journal"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := make([]string, 0, 5)
	kept = append(kept, "other.snapshot.tmp-1", "backup.snapshot.tmp-notmine", "backup.snapshot.tmp-", "backup.snapshot.tmp--journal")
	for _, name := range kept {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "backup.snapshot.tmp-9"), 0o700); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, "backup.snapshot.tmp-9")
	if err := store.Snapshot(ctx, db, filepath.Join(dir, "backup.snapshot")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := append([]string{"backup.snapshot"}, kept...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("directory after the snapshot = %v, want %v", got, want)
	}
}

// TestSnapshotCancelledDuringTheCopy (#763): a ctx that ends while the
// copy waits for a lock — another connection holds the database in an
// exclusive transaction — ends the snapshot with its error (modernc.org/sqlite
// interrupts the statement), leaves the
// path as it was and no temporary file.
func TestSnapshotCancelledDuringTheCopy(t *testing.T) {
	t.Parallel()
	live := filepath.Join(t.TempDir(), "matter.db")
	db, err := store.OpenSQLite(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	holder, err := store.OpenSQLite(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	conn, err := holder.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(t.Context(), `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.ExecContext(context.Background(), `ROLLBACK`) })
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.snapshot")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- store.Snapshot(ctx, db, path) }()
	// The snapshot is in the copy once its temporary file exists: the
	// target check and the leftovers come before it.
	for len(tmpFiles(t, dir)) == 0 {
		runtime.Gosched()
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Snapshot cancelled during the copy = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the path after the cancelled copy: %v, want none", err)
	}
	if left := tmpFiles(t, dir); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}
