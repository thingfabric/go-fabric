// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// nextStart is how the next start takes the store second, and the event number it then has.
func nextStart(t *testing.T, dir string) (why Reason, event uint64) {
	t.Helper()
	_, got := mustBegin(t, dir, three)
	if got[1].Err != nil || got[1].NumbersErr != nil {
		t.Fatalf("%+v", got[1])
	}
	return got[1].Reason, readStore(t, filepath.Join(dir, second)).event
}

// dropStore removes the files of the store name with the suffixes, all of them without any.
func dropStore(t *testing.T, dir, name string, suffixes ...string) {
	t.Helper()
	if len(suffixes) == 0 {
		suffixes = []string{"", "-wal", "-shm"}
	}
	for _, suffix := range suffixes {
		if err := os.Remove(filepath.Join(dir, name+suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// A store the daemon made while it ran is its own at the next start. Every other one that
// no start named is raised once, for it may have come out of an archive.
func TestAStoreMadeWhileRunning(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, after func(t *testing.T, dir string, d *Directory)
		reason        Reason
		event         uint64
	}{
		"made and told": {after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), newer)
			opened(t, d, second)
			opened(t, d, second) // once more changes nothing
		}, reason: Running, event: newer.event},
		"made, and the end before it was told": {after: func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), newer)
		}, reason: AtRest, event: newer.event + raised},
		"lay there": {before: func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
		}, after: func(t *testing.T, _ string, d *Directory) {
			t.Helper()
			opened(t, d, second)
		}, reason: AtRest, event: older.event + raised},
		"lay there under another name": {before: func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, "old.db"), older)
		}, after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			if err := os.Rename(filepath.Join(dir, "old.db"), filepath.Join(dir, second)); err != nil {
				t.Fatal(err)
			}
			opened(t, d, second)
		}, reason: AtRest, event: older.event + raised},
		"deleted and made again": {before: func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
		}, after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			for range 2 {
				dropStore(t, dir, second)
				if err := d.Forget(second); err != nil {
					t.Fatal(err)
				}
				writeStore(t, filepath.Join(dir, second), newer)
				opened(t, d, second)
			}
		}, reason: Running, event: newer.event},
		"deleted, and an old one put there": {after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), newer)
			opened(t, d, second)
			dropStore(t, dir, second)
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			writeStore(t, filepath.Join(dir, second), older)
		}, reason: AtRest, event: older.event + raised},
		"reset in place": {after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), newer)
			opened(t, d, second)
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			opened(t, d, second) // the role is up again
		}, reason: Running, event: newer.event},
		"reset in place, and the end before it was told": {after: func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), newer)
			opened(t, d, second)
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
		}, reason: AtRest, event: newer.event + raised},
		"lay there, and its copies were forgotten": {before: func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
		}, after: func(t *testing.T, _ string, d *Directory) {
			t.Helper()
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			opened(t, d, second)
		}, reason: AtRest, event: older.event + raised},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			if tc.before != nil {
				tc.before(t, dir, nil)
			}
			d, _ := mustBegin(t, dir, one)
			tc.after(t, dir, d)
			for i := range 2 {
				want := tc.reason
				if i == 1 {
					want = Running
				}
				if reason, event := nextStart(t, dir); reason != want || event != tc.event {
					t.Errorf("start %d: %v with event number %d, want %v with %d", i, reason, event, want, tc.event)
				}
			}
			// The same store out of an archive is raised all the same.
			if reason, event := nextStart(t, archive(t, dir)); reason != AtRest || event != tc.event+raised {
				t.Errorf("out of an archive: %v with event number %d, want %v with %d", reason, event, AtRest, tc.event+raised)
			}
		})
	}
}

// A name without a store of the daemon's behind it does not come onto the marker.
func TestOpenedNeedsAStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	for range 2 { // no file, then one no role has set up
		if _, err := d.Opened(t.Context(), second); !errors.Is(err, store.ErrNoStore) {
			t.Errorf("Opened = %v, want ErrNoStore", err)
		}
		db := openStore(t, filepath.Join(dir, second))
		if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS x (y)`); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if m, _, err := readMark(filepath.Join(dir, Marker)); err != nil || slices.Contains(m.Taken, second) {
		t.Errorf("the marker lists %q, %v", m.Taken, err)
	}
	dropStore(t, dir, second)
	writeStore(t, filepath.Join(dir, second), newer)
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Opened(t.Context(), second); !errors.Is(err, ErrNotBegun) {
		t.Errorf("Opened = %v, want ErrNotBegun", err)
	}
	if isThere(t, filepath.Join(dir, Marker)) {
		t.Error("Opened made a marker in a directory that was replaced under the daemon")
	}
}

// A process that ends before the marker changes leaves a store the next start checks.
func TestAnAnnouncementCut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	writeStore(t, filepath.Join(dir, second), newer)
	cut := func(string) bool { return true }
	d.steps = cut
	if _, err := d.Opened(t.Context(), second); !errors.Is(err, errInterrupted) {
		t.Fatalf("Opened = %v, want it cut", err)
	}
	if reason, event := nextStart(t, archiveWithMarker(t, dir)); reason != AtRest || event != newer.event+raised {
		t.Errorf("%v with event number %d", reason, event)
	}
	d.steps = nil
	opened(t, d, second)
	dropStore(t, dir, second)
	d.steps = cut
	if err := d.Forget(second); !errors.Is(err, errInterrupted) {
		t.Fatalf("Forget = %v, want it cut", err)
	}
	// The store is gone, and the marker says there was one.
	if _, got := mustBegin(t, dir, three); got[1].Reason != Missing {
		t.Errorf("%+v, want it missing", got[1])
	}
}

// archiveWithMarker is a copy of dir as the next start of the daemon finds it.
func archiveWithMarker(t *testing.T, dir string) string {
	t.Helper()
	to := archive(t, dir)
	write(t, filepath.Join(to, Marker), read(t, filepath.Join(dir, Marker)))
	return to
}

// The marker a start had no room for lists a store that was told of meanwhile.
func TestAnAnnouncementMakesUpForTheMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d, _ := mustBegin(t, dir, one)
	m, _, err := readMark(filepath.Join(dir, Marker))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	d.unsaved, d.first = &m, true
	writeStore(t, filepath.Join(dir, second), newer)
	opened(t, d, second)
	if reason, event := nextStart(t, dir); reason != Running || event != newer.event {
		t.Errorf("%v with event number %d", reason, event)
	}
}

// Stores are told of by more than one goroutine and more than one Directory on the same
// data directory, while backups run; none is lost from the marker.
func TestAnnouncementsWhileTaking(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	a, _ := mustBegin(t, dir, one)
	b, _ := beginBeside(t, dir, Set{})
	names := make([]string, 0, 6)
	var wg sync.WaitGroup
	for i := range cap(names) {
		name := fmt.Sprintf("made-%d.db", i)
		names = append(names, name)
		writeStore(t, filepath.Join(dir, name), newer)
		wg.Go(func() {
			d := a
			if i%2 == 1 {
				d = b
			}
			if _, err := d.Opened(t.Context(), name); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		for range 3 {
			if err := a.Take(t.Context(), closedOf(a, node), nil); err != nil && !errors.Is(err, ErrLeftOut) {
				t.Error(err)
			}
		}
	})
	wg.Wait()
	var set Set
	for _, n := range names {
		set.Stores = append(set.Stores, Store{Name: n})
	}
	if err := a.Remove(); err != nil {
		t.Fatal(err)
	}
	_, got := mustBegin(t, dir, set)
	for _, it := range got {
		if it.Reason != Running {
			t.Errorf("%s: %v, want running", it.Name, it.Reason)
		}
	}
}

// A file system gives a new file the number of one that was removed, and os.SameFile then
// calls the two one. What the package writes and removes itself, and what Begin replaced, is
// no store that lay there; a store that is gone without a Forget may have been renamed, so the
// one with its number is raised, once.
func TestAStoreWithTheFileNumberOfAnother(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		former string
		reason Reason
	}{
		"of a marker in the making": {begunFile, Running},
		"of a log":                  {"gone.db-wal", Running},
		"of a temporary file":       {Marker + ".tmp-1", Running},
		"of a lock":                 {"gone.db.lock", Running},
		"of a former snapshot":      {node + ".snapshot", Running},
		"of a plain file":           {settings, Running},
		"of a file Take is given":   {"late.json", Running},
		"of a store":                {"gone.db", AtRest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, made := t.TempDir(), filepath.Join(t.TempDir(), "made.db")
			writeStore(t, filepath.Join(dir, node), older)
			writeStore(t, made, newer)
			// A hard link stands for the number that is used again.
			if err := os.Link(made, filepath.Join(dir, tc.former)); err != nil {
				t.Fatal(err)
			}
			d, _ := mustBegin(t, dir, Set{Stores: one.Stores, Files: []File{{Name: settings}}})
			if tc.former == "late.json" {
				take(t, d, node, "late.json")
				if err := d.Remove(); err != nil {
					t.Fatal(err)
				}
			}
			opened(t, d, node) // takes the former snapshot away
			if err := os.Remove(filepath.Join(dir, tc.former)); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Rename(made, filepath.Join(dir, second)); err != nil {
				t.Fatal(err)
			}
			opened(t, d, second)
			want := newer.event
			if tc.reason == AtRest {
				want += raised
			}
			if reason, event := nextStart(t, dir); reason != tc.reason || event != want {
				t.Errorf("%v with event number %d, want %v with %d", reason, event, tc.reason, want)
			}
		})
	}
}
