// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"os"
	"path/filepath"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// copyOf is a copy of the closed store file outside of its directory, as somebody keeps
// one by hand.
func copyOf(t *testing.T, file string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "old.db")
	write(t, to, read(t, file))
	return to
}

// goOn has the store at file use 500 more event numbers, which a peer then knows, and
// returns the last.
func goOn(t *testing.T, file string) uint64 {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	st := store.New(db)
	n, _, err := st.GetMetadataCounter(t.Context(), store.MetadataKeyEventNumber)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMetadataCounter(t.Context(), store.MetadataKeyEventNumber, n+500); err != nil {
		t.Fatal(err)
	}
	return n + 500
}

// An old copy of a store that is put where no store of that name lies is not taken for
// the daemon's own, whatever the marker said of the name: its numbers rise, once.
func TestAnOldCopyWhereNoStoreLayIsRaised(t *testing.T) {
	t.Parallel()
	for name, lay := range map[string]func(t *testing.T, dir string) (old string, seen uint64){
		"new at the start before": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			old := copyOf(t, filepath.Join(dir, second))
			dropStore(t, dir, second)
			mustBegin(t, dir, three)
			return old, older.event + 500
		},
		"missing at the start before": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			mustBegin(t, dir, three)
			old := copyOf(t, filepath.Join(dir, second))
			seen := goOn(t, filepath.Join(dir, second))
			dropStore(t, dir, second)
			for range 2 { // the marker keeps that there was one
				if _, got := mustBegin(t, dir, three); got[1].Reason != Missing {
					t.Errorf("%+v, want it missing", got[1])
				}
			}
			return old, seen
		},
		"gone at a start that did not name it": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			mustBegin(t, dir, three)
			old := copyOf(t, filepath.Join(dir, second))
			seen := goOn(t, filepath.Join(dir, second))
			dropStore(t, dir, second)
			mustBegin(t, dir, one)
			return old, seen
		},
		"damaged at the start before": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			d, _ := mustBegin(t, dir, three)
			old := copyOf(t, filepath.Join(dir, second))
			take(t, d, node, second)
			seen := goOn(t, filepath.Join(dir, second))
			tear(t, filepath.Join(dir, second))
			tear(t, filepath.Join(dir, Dir, second))
			if _, got := mustBegin(t, dir, three); got[1].Reason != Refused {
				t.Errorf("%+v, want it refused", got[1])
			}
			dropStore(t, dir, second)
			return old, seen
		},
		"forgotten": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			d, _ := mustBegin(t, dir, three)
			old := copyOf(t, filepath.Join(dir, second))
			seen := goOn(t, filepath.Join(dir, second))
			dropStore(t, dir, second)
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			return old, seen
		},
		"forgotten before its file was deleted": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			writeStore(t, filepath.Join(dir, second), older)
			d, _ := mustBegin(t, dir, three)
			old := copyOf(t, filepath.Join(dir, second))
			seen := goOn(t, filepath.Join(dir, second))
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			dropStore(t, dir, second)
			return old, seen
		},
		"deleted and forgotten once more": func(t *testing.T, dir string) (string, uint64) {
			t.Helper()
			mustBegin(t, dir, one)
			writeStore(t, filepath.Join(dir, second), older)
			d, _ := mustBegin(t, dir, three) // raised by a start of the running directory
			old := copyOf(t, filepath.Join(dir, second))
			seen := goOn(t, filepath.Join(dir, second))
			dropStore(t, dir, second)
			if err := d.Forget(second); err != nil {
				t.Fatal(err)
			}
			return old, seen
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			old, seen := lay(t, dir)
			if _, err := os.Stat(filepath.Join(dir, second)); err == nil {
				t.Fatal("the store still lies there")
			}
			live := filepath.Join(dir, second)
			write(t, live, read(t, old))
			had := readStore(t, live).event
			for i := range 2 {
				_, got := mustBegin(t, dir, three)
				if got[1].Source != Live || got[1].NumbersErr != nil || i == 0 && got[1].Reason == Running {
					t.Errorf("start %d: %+v", i, got[1])
				}
				if n := readStore(t, live).event; n != had+raised || n <= seen {
					t.Errorf("start %d: the event number is %d, want one step above %d and above the %d a peer saw", i, n, had, seen)
				}
			}
		})
	}
}

// Every start of a process sees what was laid there since the one before: an old file that
// none of them names is not taken for one the daemon made.
func TestAnOldFileLaidInBetweenTwoStarts(t *testing.T) {
	t.Parallel()
	dir, _ := threeStores(t)
	late := filepath.Join(dir, "late.db")
	writeStore(t, late, older)
	d, _ := beginBeside(t, dir, three)
	opened(t, d, "late.db")
	_, got := mustBegin(t, dir, Set{Stores: []Store{{Name: "late.db"}}})
	if n := readStore(t, late).event; got[0].Reason != AtRest || n != older.event+raised {
		t.Errorf("%+v with event number %d, want it raised", got[0], n)
	}
}
