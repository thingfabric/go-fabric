// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/smalldisk"
	"thingfabric.dev/go-fabric/store"
)

// endless is a statement that ends with its context alone.
const endless = `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT COUNT(*) FROM c, (SELECT COUNT(*) FROM matter_settings)`

// cutShort ends a statement on db with its context, which leaves the pool without
// a connection: database/sql keeps none SQLite was interrupted on.
func cutShort(t *testing.T, db *sql.DB) {
	t.Helper()
	// On a loaded machine a context may end before the statement begins, which
	// keeps the connection.
	for wait := 20 * time.Millisecond; wait < time.Minute; wait *= 2 {
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		var n int
		err := db.QueryRowContext(ctx, endless).Scan(&n)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the endless statement = %v, want the end of its context", err)
		}
		if db.Stats().OpenConnections == 0 {
			return
		}
	}
	t.Fatal("the pool keeps the connection of a statement that was cut short")
}

func sizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func journalMode(t *testing.T, db *sql.DB) string {
	t.Helper()
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	return mode
}

// The files beside an open store keep their names and do not shrink when its last
// connection goes: an archiver that has listed them finds them.
func TestTheLogStaysWhileTheStoreIsOpen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "matter.db")
	db, err := store.OpenSQLite(path, walMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	// With its pages in the file, nothing keeps SQLite from removing the log with
	// the last connection.
	if _, err := db.Exec(`PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		t.Fatal(err)
	}
	before := sizeOf(t, path+"-wal")
	cutShort(t, db)
	if after := sizeOf(t, path+"-wal"); after < before || before == 0 {
		t.Errorf("the log has %d bytes, and had %d", after, before)
	}
	if err := store.New(db).SetSetting(t.Context(), store.Setting("after"), "1"); err != nil {
		t.Error(err)
	}
	if after := sizeOf(t, path+"-wal"); after < before {
		t.Errorf("the log has %d bytes after the next write, and had %d", after, before)
	}
}

// After Close the database file alone is the whole store, also where a statement cut
// short took the last connection before it.
func TestACloseLeavesTheWholeStoreInItsFile(t *testing.T) {
	t.Parallel()
	for _, cut := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "matter.db")
		db, err := store.OpenSQLite(path, walMode)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Apply(t.Context(), db, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.New(db).SetSetting(t.Context(), store.Setting("confirmed"), "yes"); err != nil {
			t.Fatal(err)
		}
		if cut {
			cutShort(t, db)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if n := sizeOf(t, path+"-wal"); n != 0 {
			t.Errorf("cut %v: %d bytes are left in the log", cut, n)
		}
		b, err := os.ReadFile(path) //nolint:gosec // the test's own file
		if err != nil {
			t.Fatal(err)
		}
		alone := filepath.Join(t.TempDir(), "copy.db")
		if err := os.WriteFile(alone, b, 0o600); err != nil {
			t.Fatal(err)
		}
		copied, err := store.OpenSQLite(alone)
		if err != nil {
			t.Fatal(err)
		}
		if v, _, err := store.New(copied).GetSetting(t.Context(), store.Setting("confirmed")); err != nil || v != "yes" {
			t.Errorf("cut %v: the file alone holds %q, %v", cut, v, err)
		}
		_ = copied.Close()
	}
}

// A handle that closes leaves the log to the others on the file, and one whose file
// the host removed makes none.
func TestACloseLeavesTheLogOfAnotherHandle(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "matter.db")
	var dbs [2]*sql.DB
	for i := range dbs {
		db, err := store.OpenSQLite(path, walMode)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Apply(t.Context(), db, nil); err != nil {
			t.Fatal(err)
		}
		dbs[i] = db
	}
	before := sizeOf(t, path+"-wal")
	if err := dbs[0].Close(); err != nil {
		t.Fatal(err)
	}
	if after := sizeOf(t, path+"-wal"); after < before || before == 0 {
		t.Errorf("the log has %d bytes, and had %d", after, before)
	}
	if runtime.GOOS == "windows" {
		return // which removes no file that is open
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := dbs[1].Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the close made a file where the host had removed one")
	}
}

// A store in a rollback-journal mode becomes one in the write-ahead log with its
// first open, and stays one for a release that names no mode. While another
// connection uses the file the open fails, and the next one converts it.
func TestAStoreTakesTheWriteAheadLog(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "matter.db")
	old, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	if err := store.Apply(t.Context(), old, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.New(old).SetSetting(t.Context(), store.Setting("kept"), "yes"); err != nil {
		t.Fatal(err)
	}
	if got := journalMode(t, old); got != "delete" {
		t.Fatalf("the store begins in mode %s", got)
	}
	tx, err := old.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM matter_settings`); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(path, walMode, "busy_timeout(50)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(t.Context()); err == nil {
		t.Error("the store was converted under a transaction of another connection")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := journalMode(t, db); got != "wal" {
		t.Errorf("the mode is %s once the file is free, want wal", got)
	}
	if err := errors.Join(old.Close(), db.Close()); err != nil {
		t.Fatal(err)
	}
	if old, err = store.OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	if got := journalMode(t, old); got != "wal" {
		t.Errorf("opened without a mode the store is in %s", got)
	}
	if v, _, err := store.New(old).GetSetting(t.Context(), store.Setting("kept")); err != nil || v != "yes" {
		t.Errorf("the store holds %q, %v", v, err)
	}
}

// A store opens on a disk without a free block, in the write-ahead log as in the
// rollback journal it has from an earlier release, and is read. The handle writes
// once there is room.
func TestAStoreOpensOnAFullDisk(t *testing.T) {
	t.Parallel()
	disk := smalldisk.New(t)
	for _, mode := range []string{walMode, "journal_mode(DELETE)"} {
		path := filepath.Join(disk.Dir, mode+".db")
		db, err := store.OpenSQLite(path, mode)
		if err != nil {
			t.Fatal(err)
		}
		applyAll(t, db)
		if err := errors.Join(store.New(db).SetSetting(t.Context(), store.Setting("kept"), "yes"), db.Close()); err != nil {
			t.Fatal(err)
		}
		disk.Fill()
		if db, err = store.OpenSQLite(path, walMode); err != nil {
			t.Fatal(err)
		}
		applyAll(t, db)
		s := store.New(db)
		if v, _, err := s.GetSetting(t.Context(), store.Setting("kept")); err != nil || v != "yes" {
			t.Errorf("%s: the store on the full disk holds %q, %v", mode, v, err)
		}
		if err := s.SetSetting(t.Context(), store.Setting("refused"), "yes"); err == nil {
			t.Errorf("%s: a write on the full disk reported success", mode)
		}
		disk.Free()
		if err := s.SetSetting(t.Context(), store.Setting("later"), "yes"); err != nil {
			t.Errorf("%s: a write once there is room: %v", mode, err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if db, err = store.OpenSQLite(path, walMode); err != nil {
			t.Fatal(err)
		}
		if got := journalMode(t, db); got != "wal" {
			t.Errorf("%s: the next open with room is in mode %s", mode, got)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A directory that takes no new file is no obstacle to a store that ran there: its
// files are in place.
func TestAStoreOpensWhereNoFileCanBeMade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "matter.db")
	db, err := store.OpenSQLite(path, walMode)
	if err != nil {
		t.Fatal(err)
	}
	applyAll(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a directory
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // a directory
	if db, err = store.OpenSQLite(path, walMode); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	applyAll(t, db)
	if err := store.New(db).SetSetting(t.Context(), store.Setting("written"), "yes"); err != nil {
		t.Errorf("a write into the files that are there: %v", err)
	}
}

// The log of a store behind a symbolic link lies beside the link's target, and a close
// brings it into the file there.
func TestACloseLeavesTheWholeStoreBehindALink(t *testing.T) {
	t.Parallel()
	target, link := filepath.Join(t.TempDir(), "real.db"), filepath.Join(t.TempDir(), "matter.db")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic link on this file system: %v", err)
	}
	db, err := store.OpenSQLite(link, walMode)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	cutShort(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if n := sizeOf(t, target+"-wal"); n != 0 {
		t.Errorf("%d bytes are left in the log", n)
	}
}

// While writes go on and some are cut short, no file of the store vanishes or shrinks:
// an archiver that lists the directory and then reads each file finds every one with at
// least the bytes it was listed with. The index -shm keeps its name alone: SQLite makes
// it anew when the pool was empty, and a backup leaves it out.
func TestNoFileOfAStoreUnderLoadVanishesOrShrinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(dir, "matter.db"), walMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	s := store.New(db)
	done := make(chan error, 1)
	go func() {
		for i := range 400 {
			ctx, cancel := context.WithCancel(t.Context())
			if i%5 == 4 { // while it runs, or before
				go cancel()
			}
			err := s.SetSetting(ctx, store.Setting("load"), strings.Repeat("x", 1+i*16))
			cancel()
			if err != nil && i%5 != 4 {
				done <- err
				return
			}
		}
		done <- nil
	}()
	listed := map[string]int64{}
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		default:
		}
		for name, size := range listed {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("a listed file is gone: %v", err)
			}
			if info.Size() < size && !strings.HasSuffix(name, "-shm") {
				t.Fatalf("%s has %d bytes, and had %d", name, info.Size(), size)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				t.Fatalf("a listed file is gone: %v", err)
			}
			listed[e.Name()] = info.Size()
		}
	}
	if listed["matter.db-wal"] == 0 {
		t.Error("the store has no log")
	}
}
