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
	"slices"
	"strings"
	"testing"
)

// copyFile copies the file from onto to.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// setRows writes the settings k<from>..k<to-1> with values of word.
func setRows(t *testing.T, db *sql.DB, word string, from, to int) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := from; i < to; i++ {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO matter_settings(key, value) VALUES(?, ?)`, fmt.Sprintf("k%04d", i), fmt.Sprintf("%s-%0200d", word, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// content is every setting of the database at path, opened as a role opens
// it, with SQLite's verdict on the file first.
func content(t *testing.T, path string) string {
	t.Helper()
	db, err := OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var verdict string
	if err := db.QueryRow(`PRAGMA integrity_check(1)`).Scan(&verdict); err != nil {
		t.Fatalf("integrity check: %v", err)
	}
	rows, err := db.Query(`SELECT key || '=' || value FROM matter_settings WHERE key NOT IN (?, ?) ORDER BY key`, SettingRestored.Name(), settingStart.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{"integrity: " + verdict}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, "\n")
}

// killedStore is a directory with what a killed process leaves of a database
// in journal mode mode, store.db and its log or journal, and a snapshot of
// an earlier moment, snap.db. before is the content the store has to be
// opened with, snapshotted that of the snapshot.
func killedStore(t *testing.T, mode string) (lay func(t *testing.T) (path, snapshot string), before, snapshotted string) {
	t.Helper()
	dir := t.TempDir()
	live, snap := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	// A cache of few pages spills an open transaction into the file, which
	// is what leaves a journal to roll back.
	db, err := OpenSQLite(live, "journal_mode("+mode+")", "cache_size(5)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	setRows(t, db, "old", 0, 300)
	if err := Snapshot(t.Context(), db, snap); err != nil {
		t.Fatal(err)
	}
	if mode == "WAL" {
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM matter_settings WHERE key < 'k0250' AND CAST(substr(key, 2) AS INTEGER) % 2 = 0`); err != nil {
		t.Fatal(err)
	}
	setRows(t, db, "new", 100, 200)
	setRows(t, db, "new", 1000, 1100)
	companion := "-wal"
	if mode != "WAL" {
		companion = "-journal"
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		if _, err := tx.Exec(`UPDATE matter_settings SET value = 'open' || value`); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(dir, "kept")
	copyFile(t, live, kept)
	copyFile(t, live+companion, kept+companion)
	lay = func(t *testing.T) (path, snapshot string) {
		t.Helper()
		d := t.TempDir()
		path, snapshot = filepath.Join(d, "store.db"), filepath.Join(d, "snap.db")
		copyFile(t, kept, path)
		copyFile(t, kept+companion, path+companion)
		copyFile(t, snap, snapshot)
		return path, snapshot
	}
	p, s := lay(t)
	before, snapshotted = content(t, p), content(t, s)
	if before == snapshotted || !strings.HasPrefix(before, "integrity: ok\n") || !strings.HasPrefix(snapshotted, "integrity: ok\n") {
		t.Fatal("the fixture does not tell the two stores apart")
	}
	return lay, before, snapshotted
}

// A snapshot restored over the store a killed process left opens as the
// snapshot: nothing of the former store's log or journal is played into it.
// The snapshot stays, and nothing else is left in the directory.
func TestRestoreOverAKilledStore(t *testing.T) {
	for _, mode := range []string{"WAL", "DELETE"} {
		t.Run(mode, func(t *testing.T) {
			lay, _, snapshotted := killedStore(t, mode)
			path, snapshot := lay(t)
			if err := Restore(t.Context(), snapshot, path); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			if want := []string{"snap.db", "store.db", "store.db.lock"}; !slices.Equal(names, want) {
				t.Errorf("the directory holds %v, want %v", names, want)
			}
			if got := content(t, path); got != snapshotted {
				t.Errorf("the restored store is not the snapshot:\n%.200s", got)
			}
			if got := content(t, snapshot); got != snapshotted {
				t.Error("the snapshot changed")
			}
		})
	}
}

// Wherever the process ends during a restore, the next open finds the former
// store with its log or journal, or the restored one, whole either way; and
// a process that ends again while it finishes the restore changes nothing of
// that.
func TestRestoreInterruptedAtEachStep(t *testing.T) {
	for _, mode := range []string{"WAL", "DELETE"} {
		t.Run(mode, func(t *testing.T) {
			lay, before, snapshotted := killedStore(t, mode)
			var steps []string
			path, snapshot := lay(t)
			if err := restore(t.Context(), snapshot, path, func(s string) bool {
				steps = append(steps, s)
				return false
			}); err != nil {
				t.Fatal(err)
			}
			decided := slices.Index(steps, "decide") + 1
			if decided == 0 || len(steps) < decided+5 {
				t.Fatalf("steps: %q", steps)
			}
			at := func(want string) restoreSteps { return func(s string) bool { return s == want } }
			for i, step := range steps {
				want, name := before, "the former store"
				if i >= decided {
					want, name = snapshotted, "the snapshot"
				}
				t.Run(step, func(t *testing.T) {
					path, snapshot := lay(t)
					if err := restore(t.Context(), snapshot, path, at(step)); !errors.Is(err, errInterrupted) {
						t.Fatalf("restore = %v, want the interruption", err)
					}
					if got := content(t, path); got != want {
						t.Errorf("the store is not %s:\n%.200s", name, got)
					}
				})
				if i < decided {
					continue
				}
				for _, second := range steps[decided:] {
					path, snapshot := lay(t)
					if err := restore(t.Context(), snapshot, path, at(step)); !errors.Is(err, errInterrupted) {
						t.Fatalf("restore = %v, want the interruption", err)
					}
					if err := finishRestore(path, at(second)); err != nil && !errors.Is(err, errInterrupted) {
						t.Fatal(err)
					}
					if got := content(t, path); got != snapshotted {
						t.Errorf("ended before %q and then before %q: the store is not the snapshot", step, second)
					}
				}
			}
		})
	}
}

// A file that is no whole, sound database is refused by its class, and the
// store in its place stays as it was, its log included.
func TestRestoreRefusesAnUnsoundSnapshot(t *testing.T) {
	lay, before, snapshotted := killedStore(t, "WAL")
	for _, tc := range []struct {
		name  string
		spoil func(snapshot string) error
		want  error
	}{
		{"missing", os.Remove, fs.ErrNotExist},
		{"empty", func(s string) error { return os.Truncate(s, 0) }, ErrSnapshotUnsound},
		{"cut short", func(s string) error { return os.Truncate(s, 3*4096) }, ErrSnapshotUnsound},
		{"no database", func(s string) error {
			return os.WriteFile(s, []byte(strings.Repeat("no database ", 1000)), 0o600)
		}, ErrSnapshotUnsound},
		{"with a log of its own", func(s string) error {
			return os.WriteFile(s+"-wal", []byte("frames"), 0o600)
		}, ErrSnapshotUnsound},
		{"of a newer release", func(s string) error {
			db, err := OpenSQLite(s)
			if err != nil {
				return err
			}
			_, err = db.Exec(`UPDATE matter_metadata SET value = ? WHERE key = ?`, SchemaVersion+1, metadataKeySchemaVersion)
			return errors.Join(err, db.Close())
		}, ErrSchemaNewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, snapshot := lay(t)
			if err := tc.spoil(snapshot); err != nil {
				t.Fatal(err)
			}
			if err := Restore(t.Context(), snapshot, path); !errors.Is(err, tc.want) {
				t.Errorf("Restore = %v, want %v", err, tc.want)
			}
			if left, _ := filepath.Glob(path + ".*"); !slices.Equal(left, []string{path + ".lock"}) {
				t.Errorf("left beside the store: %v", left)
			}
			if got := content(t, path); got != before {
				t.Error("the store changed")
			}
		})
	}
	t.Run("the store itself", func(t *testing.T) {
		path, _ := lay(t)
		link := filepath.Join(filepath.Dir(path), "link")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{path, path + "-wal", link} {
			if err := Restore(t.Context(), s, path); !errors.Is(err, ErrSnapshotTarget) {
				t.Errorf("Restore of %s = %v, want ErrSnapshotTarget", filepath.Base(s), err)
			}
		}
	})
	t.Run("a context that ended", func(t *testing.T) {
		path, snapshot := lay(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := Restore(ctx, snapshot, path); !errors.Is(err, context.Canceled) || errors.Is(err, ErrSnapshotUnsound) {
			t.Errorf("Restore = %v, want the context's end", err)
		}
		if got := content(t, path); got != before {
			t.Error("the store changed")
		}
	})
	t.Run("into an empty place", func(t *testing.T) {
		_, snapshot := lay(t)
		path := filepath.Join(t.TempDir(), "fresh.db")
		if err := Restore(t.Context(), snapshot, path); err != nil {
			t.Fatal(err)
		}
		if got := content(t, path); got != snapshotted {
			t.Error("the restored store is not the snapshot")
		}
	})
}

// A store in use is not replaced: a handle of this process, or one of its
// connections, refuses the restore, and while a restore runs the file is not
// opened.
func TestRestoreRefusesAStoreInUse(t *testing.T) {
	lay, _, snapshotted := killedStore(t, "WAL")
	path, snapshot := lay(t)
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	var le *LockError
	if err := Restore(t.Context(), snapshot, path); !errors.As(err, &le) || le.PID != os.Getpid() {
		t.Errorf("Restore beside an open handle = %v, want a LockError of this process", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := restore(t.Context(), snapshot, path, func(string) bool {
		if db, err := OpenSQLite(path); !errors.Is(err, ErrLocked) {
			t.Errorf("OpenSQLite during a restore = %v, want ErrLocked", err)
			if err == nil {
				_ = db.Close()
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	if got := content(t, path); got != snapshotted {
		t.Error("the restored store is not the snapshot")
	}
}
