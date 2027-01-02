// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// raised is what a start adds to the event number of a store that may be an older one.
const raised = 1 << 32

const wal = "journal_mode(WAL)"

var valueKey = store.Setting("host.value")

// content is what a test reads back of a store: a value of its own and the event
// number, which must not go back.
type content struct {
	value string
	event uint64
}

func openStore(t *testing.T, file string) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(file, wal)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func fill(t *testing.T, db *sql.DB, c content) {
	t.Helper()
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	if err := st.SetSetting(t.Context(), valueKey, c.value); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMetadataCounter(t.Context(), store.MetadataKeyEventNumber, c.event); err != nil {
		t.Fatal(err)
	}
}

// writeStore writes a store with c to file and closes it.
func writeStore(t *testing.T, file string, c content) {
	t.Helper()
	db := openStore(t, file)
	fill(t, db, c)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func readStore(t *testing.T, file string) (c content) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	st := store.New(db)
	var err error
	if c.value, _, err = st.GetSetting(t.Context(), valueKey); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if c.event, _, err = st.GetMetadataCounter(t.Context(), store.MetadataKeyEventNumber); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return c
}

func write(t *testing.T, file, data string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// asFolder puts a folder in the place of file, which every user then fails to read, until
// giveBack.
func asFolder(t *testing.T, file string) (giveBack func()) {
	t.Helper()
	away := filepath.Join(t.TempDir(), "away")
	if err := errors.Join(os.Rename(file, away), os.Mkdir(file, 0o700)); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(file, "x"), "x")
	return func() {
		if err := errors.Join(os.RemoveAll(file), os.Rename(away, file)); err != nil {
			t.Fatal(err)
		}
	}
}

func isThere(t *testing.T, file string) bool {
	t.Helper()
	there, err := exists(file)
	if err != nil {
		t.Fatal(err)
	}
	return there
}

// tear makes the store file a torn copy of itself: its second half is missing.
func tear(t *testing.T, file string) {
	t.Helper()
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(file, info.Size()/2); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(file + "-wal")
	_ = os.Remove(file + "-shm")
}

// zeroLastPage makes the store file the torn copy of a file that was being written.
func zeroLastPage(t *testing.T, file string) {
	t.Helper()
	b := read(t, file)
	write(t, file, b[:len(b)-4096]+string(make([]byte, 4096)))
}

// tree is every file below dir with its content, but for the index and the lock files,
// which each open touches.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || strings.HasSuffix(p, "-shm") || strings.HasSuffix(p, ".lock") || strings.HasSuffix(p, ".pid") {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		if strings.HasSuffix(p, "-wal") && len(b) == 0 {
			return err
		}
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("%s: the directory holds %v, want %v unchanged", what, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

// holding names the files below dir that hold the bytes of marker.
func holding(t *testing.T, dir, marker string) (out []string) {
	t.Helper()
	for name, data := range tree(t, dir) {
		if bytes.Contains([]byte(data), []byte(marker)) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// leftOut applies [Excludes] as an archiver does that matches a pattern with the end of
// a path.
func leftOut(rel string) bool {
	names := strings.Split(filepath.ToSlash(rel), "/")
	for _, pattern := range Excludes() {
		n := strings.Count(pattern, "/") + 1
		if len(names) < n {
			continue
		}
		if ok, _ := path.Match(pattern, strings.Join(names[len(names)-n:], "/")); ok {
			return true
		}
	}
	return false
}

// archive is a new directory with what a backup of dir brings back.
func archive(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		switch {
		case leftOut(rel) && e.IsDir():
			return filepath.SkipDir
		case leftOut(rel):
			return nil
		case e.IsDir():
			return os.Mkdir(filepath.Join(to, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		return errors.Join(err, os.WriteFile(filepath.Join(to, rel), b, 0o600))
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// mustBegin is the start of a new process on dir.
func mustBegin(t *testing.T, dir string, set Set) (*Directory, []Decision) {
	t.Helper()
	endProcess(t, dir)
	return beginBeside(t, dir, set)
}

// endProcess forgets what this process knows of dir, as its end would.
func endProcess(t *testing.T, dir string) {
	t.Helper()
	at, err := resolvedDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	directories.mu.Lock()
	defer directories.mu.Unlock()
	delete(directories.by, at)
}

// beginBeside is one more start of the same process, of another role for instance.
func beginBeside(t *testing.T, dir string, set Set) (*Directory, []Decision) {
	t.Helper()
	d, decisions, err := Begin(t.Context(), dir, set)
	if err != nil {
		t.Fatal(err)
	}
	if d.unsaved == nil && !isThere(t, filepath.Join(dir, Marker)) {
		t.Error("a start that decided left no marker")
	}
	return d, decisions
}

// take writes a snapshot of the closed stores among names, and of the plain files, which
// end in .json.
func take(t *testing.T, d *Directory, names ...string) {
	t.Helper()
	stores := map[string]Snapshotter{}
	var files []File
	for _, n := range names {
		if filepath.Ext(n) == ".json" {
			files = append(files, File{Name: n})
			continue
		}
		stores[n] = d.Closed(n)
	}
	if err := d.Take(t.Context(), stores, files); err != nil {
		t.Fatal(err)
	}
}

// missedBy is a Take that is to make an incomplete snapshot: what it missed.
func missedBy(t *testing.T, d *Directory, stores map[string]Snapshotter, files []File) []Missed {
	t.Helper()
	err := d.Take(t.Context(), stores, files)
	var incomplete *IncompleteError
	if !errors.As(err, &incomplete) || len(incomplete.Missed) == 0 || !isThere(t, filepath.Join(d.dir, Dir, manifestName)) {
		t.Fatalf("Take = %v, want an incomplete snapshot", err)
	}
	for _, m := range incomplete.Missed {
		if m.Err == nil || !errors.Is(err, m.Err) || !strings.Contains(err.Error(), m.Name) {
			t.Errorf("%v does not tell of %+v", err, m)
		}
	}
	return incomplete.Missed
}

func opened(t *testing.T, d *Directory, name string) {
	t.Helper()
	if _, err := d.Opened(t.Context(), name); err != nil {
		t.Fatal(err)
	}
}

var _ Snapshotter = func(context.Context, string) error { return nil }
