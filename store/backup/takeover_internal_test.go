// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

var both = Set{Stores: []Store{{Name: node}, {Name: "controller.db"}}}

// The marker answers for the stores it lists. One that a later start names first is
// checked and raised then, once; one that never was is new.
func TestAStoreNamedAfterTheMarkerIsTakenOver(t *testing.T) {
	t.Parallel()
	const second = "controller.db"
	lay := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		for _, n := range []string{node, second} {
			writeStore(t, filepath.Join(dir, n), older)
		}
		mustBegin(t, dir, one)
		return dir
	}
	t.Run("whole", func(t *testing.T) {
		t.Parallel()
		dir := lay(t)
		for i := range 3 {
			_, got := mustBegin(t, dir, both)
			want := Running
			if i == 0 {
				want = AtRest
			}
			if got[0].Reason != Running || got[1].Reason != want || got[1].NumbersErr != nil {
				t.Errorf("start %d: %+v, want the second store %v", i, got, want)
			}
			if c := readStore(t, filepath.Join(dir, second)); c.event != older.event+raised {
				t.Errorf("start %d: the event number is %d, want %d", i, c.event, older.event+raised)
			}
		}
		mustBegin(t, dir, one) // a start that does not name it does not forget it
		if _, got := mustBegin(t, dir, both); got[1].Reason != Running {
			t.Errorf("after a start without it: %v, want running", got[1].Reason)
		}
	})
	t.Run("torn", func(t *testing.T) {
		t.Parallel()
		dir := lay(t)
		zeroLastPage(t, filepath.Join(dir, second))
		for range 2 {
			if _, got := mustBegin(t, dir, both); got[1].Reason != Refused || got[1].Err == nil {
				t.Errorf("%+v, want it refused", got[1])
			}
		}
	})
	t.Run("new", func(t *testing.T) {
		t.Parallel()
		dir := lay(t)
		three := Set{Stores: append([]Store{{Name: "third.db"}}, both.Stores...)}
		d, got := mustBegin(t, dir, three)
		if got[0].Reason != New {
			t.Errorf("%v, want new", got[0].Reason)
		}
		writeStore(t, filepath.Join(dir, "third.db"), newer)
		opened(t, d, "third.db")
		if _, got := mustBegin(t, dir, three); got[0].Reason != Running {
			t.Errorf("%v, want running", got[0].Reason)
		}
		if c := readStore(t, filepath.Join(dir, "third.db")); c != newer {
			t.Errorf("a store that began here was raised: %+v", c)
		}
	})
}

// A step of a migration can change rows alone. The copy of before the first attempt stays
// whatever the store looks like since, and the latest lies beside it.
func TestTheFirstCopyStaysWhileAMigrationIsUnderWay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	_, got := mustBegin(t, dir, one)
	first := filepath.Join(dir, got[0].Copy)
	before := read(t, first)
	for _, value := range []string{"one", "two", "three"} {
		db := openStore(t, file)
		if _, err := db.Exec(`INSERT OR REPLACE INTO matter_settings (key, value) VALUES ('host.value', ?)`, value); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		_, got = mustBegin(t, dir, one)
		if got[0].CopyErr != nil || got[0].Copy == "" {
			t.Fatalf("decision %+v, want a copy", got[0])
		}
		if latest := filepath.Join(dir, got[0].Copy); latest == first || setting(t, latest, valueKey.Name()) != value {
			t.Errorf("the latest copy %s is not that of %q", got[0].Copy, value)
		}
		if read(t, first) != before {
			t.Fatal("the copy of before the migration was replaced")
		}
		if n, _ := filepath.Glob(filepath.Join(dir, BeforeMigration, node, "*.db")); len(n) != 2 {
			t.Errorf("the copies are %v, want two", n)
		}
	}
}

// A store that a restore has just put in place does not take the copy of the one it
// replaced with it.
func TestARestoreKeepsTheCopyOfAnUnfinishedMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	d, got := mustBegin(t, dir, one)
	first := filepath.Join(dir, got[0].Copy)
	before := read(t, first)
	take(t, d, node)
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	_, got = mustBegin(t, dir, one)
	if got[0].Reason != Restored || got[0].CopyErr != nil || got[0].Copy == "" {
		t.Fatalf("decision %+v", got[0])
	}
	if !isThere(t, first) || read(t, first) != before {
		t.Error("the copy of the store that was replaced is gone")
	}
	if filepath.Join(dir, got[0].Copy) == first {
		t.Error("the copy of the restored store is the former one")
	}
}

// setting reads a setting of the store at file, whatever its schema.
func setting(t *testing.T, file, key string) (value string) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT value FROM matter_settings WHERE key = ?`, key).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// An archiver may bring the files back readable for everybody. What a start takes over is
// its owner's alone afterwards, and nothing outside the directory is touched.
func TestWhatIsTakenOverIsItsOwnersAlone(t *testing.T) {
	t.Parallel()
	modes := runtime.GOOS != "windows" // where they say nothing about access
	open := func(t *testing.T, dir string) {
		t.Helper()
		if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil || p == dir || e.Type()&fs.ModeSymlink != 0 {
				return err
			}
			if e.IsDir() {
				return os.Chmod(p, 0o755) //nolint:gosec // what the test is about
			}
			return os.Chmod(p, 0o644) //nolint:gosec // as above
		}); err != nil {
			t.Fatal(err)
		}
	}
	mode := func(t *testing.T, path string) fs.FileMode {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	alone := func(t *testing.T, dir string, names ...string) {
		t.Helper()
		for _, n := range names {
			if m := mode(t, filepath.Join(dir, n)); modes && m&0o077 != 0 {
				t.Errorf("%s has the mode %o", n, m)
			}
		}
	}
	t.Run("at rest", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		open(t, dir)
		if _, got := mustBegin(t, dir, one); got[0].ModeErr != nil {
			t.Error(got[0].ModeErr)
		}
		alone(t, dir, node, node+"-wal")
	})
	t.Run("with a snapshot", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		snapshotBeside(t, dir)
		dir = archive(t, dir)
		open(t, dir)
		if _, got := mustBegin(t, dir, one); got[0].ModeErr != nil {
			t.Error(got[0].ModeErr)
		}
		alone(t, dir, node, Dir, filepath.Join(Dir, node), filepath.Join(Dir, manifestName), SetAside, filepath.Join(SetAside, node, node))
	})
	t.Run("behind a link that leads out", func(t *testing.T) {
		t.Parallel()
		dir, elsewhere := t.TempDir(), t.TempDir()
		target := filepath.Join(elsewhere, "real.db")
		writeStore(t, target, older)
		open(t, elsewhere)
		if err := os.Symlink(target, filepath.Join(dir, node)); err != nil {
			t.Fatal(err)
		}
		if _, got := mustBegin(t, dir, one); got[0].ModeErr != nil || got[0].Err != nil {
			t.Errorf("decision %+v", got[0])
		}
		if m := mode(t, target); modes && m != 0o644 {
			t.Errorf("the file outside the directory has the mode %o", m)
		}
	})
}

// sealed opens the store at file as a role with a sealer does.
func sealed(t *testing.T, file string) {
	t.Helper()
	db := openStore(t, file)
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	sealer, err := store.NewAESGCMSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.NewSealed(t.Context(), db, sealer)
	if err != nil {
		t.Fatal(err)
	}
	if owed, err := st.ScrubOwed(t.Context()); owed || err != nil {
		t.Fatalf("the scrub of the sealing is owed (%v)", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

const clearSecret = "SEAL-RESIDUE-MARKER-51c7a3be"

// clearStore lays a store of an earlier release with a secret in clear.
func clearStore(t *testing.T, file string) {
	t.Helper()
	unpack(t, "node/testdata/upgrade/v0.24.0-clear.db.gz", file)
	db := openStore(t, file)
	if _, err := db.Exec(`INSERT OR REPLACE INTO matter_settings (key, value) VALUES ('netcomm.wifi.networks', ?)`, clearSecret); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// Sealing a store takes its secrets in clear out of the whole directory: the copies made
// before go with the start that seals it, or with the next where that start ended early.
func TestNoCopyInClearOutlivesTheSealing(t *testing.T) {
	t.Parallel()
	former := Set{Stores: []Store{{Name: node, Former: "node.db.snapshot"}}}
	for name, told := range map[string]bool{"the start that seals": true, "the start after": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			file := filepath.Join(dir, node)
			clearStore(t, file)
			clearStore(t, filepath.Join(dir, "node.db.snapshot"))
			aside := filepath.Join(dir, SetAside, node)
			if err := os.MkdirAll(aside, 0o700); err != nil {
				t.Fatal(err)
			}
			clearStore(t, filepath.Join(aside, node))
			d, got := mustBegin(t, dir, former)
			if got[0].Copy == "" || len(got[0].Dropped) != 0 {
				t.Fatalf("decision %+v, want a copy and nothing dropped of a store in clear", got[0])
			}
			if n := len(holding(t, dir, clearSecret)); n != 4 {
				t.Fatalf("%d files hold the secret: the test cannot see a copy", n)
			}
			sealed(t, file)
			if told {
				role := openStore(t, file) // which has it open from now on
				if err := role.PingContext(t.Context()); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = role.Close() }()
				dropped, err := d.Opened(t.Context(), node)
				if err != nil || len(dropped) != 2 {
					t.Errorf("Opened = %v, %v, want the two copies named", dropped, err)
				}
			} else if _, got = mustBegin(t, dir, former); got[0].DropErr != nil || len(got[0].Dropped) != 3 {
				t.Errorf("decision %+v, want the three copies named", got[0])
			}
			if left := holding(t, dir, clearSecret); len(left) != 0 {
				t.Errorf("the secret is in %v", left)
			}
			if told {
				return // the role goes on
			}
			if _, got = mustBegin(t, dir, former); got[0].Reason != Running || len(got[0].Dropped) != 0 || got[0].DropErr != nil {
				t.Errorf("the next start: %+v", got[0])
			}
		})
	}
}

// A copy that is sealed stays, one nobody can read goes, and one that cannot be removed
// does not keep the store from starting.
func TestWhichCopiesOfASealedStoreStay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	writeStore(t, file, older)
	sealed(t, file)
	folder := filepath.Join(dir, BeforeMigration, node)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(folder, "store-v12.db"), read(t, file))
	write(t, filepath.Join(folder, "store-v11.db"), "no database")
	_, got := mustBegin(t, dir, one)
	if len(got[0].Dropped) != 1 || filepath.Base(got[0].Dropped[0]) != "store-v11.db" || got[0].DropErr != nil {
		t.Errorf("dropped %v, %v, want the unreadable one", got[0].Dropped, got[0].DropErr)
	}
	if !isThere(t, filepath.Join(folder, "store-v12.db")) {
		t.Error("the sealed copy is gone")
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // no folder keeps its files from root, or on Windows
	}
	clearStore(t, filepath.Join(folder, "store-v10.db"))
	if err := os.Chmod(folder, 0o500); err != nil { //nolint:gosec // a folder
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(folder, 0o700) }() //nolint:gosec // a folder
	if _, got = mustBegin(t, dir, one); got[0].Source != Live || got[0].DropErr == nil {
		t.Errorf("decision %+v, want the store to start and DropErr", got[0])
	}
}
