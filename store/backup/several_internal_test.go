// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// damagedText is a damaged store of the name that holds what was written last.
func damagedText(name string) string { return strings.Repeat("newest data of "+name+"\n", 300) }

// asideText is what lies set aside of name, "" for nothing.
func asideText(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, SetAside, name, name)
	if !isThere(t, path) {
		return ""
	}
	return read(t, path)
}

// Each damaged file stays set aside until the same store is restored again: one start that
// restores several keeps them all, whatever each was restored from, and so does a start of
// its own for each.
func TestEachDamagedStoreStaysSetAside(t *testing.T) {
	t.Parallel()
	names := []string{node, "second.db"}
	former := Set{Stores: []Store{{Name: names[0], Former: names[0] + ".snapshot"}, {Name: names[1], Former: names[1] + ".snapshot"}}}
	both := Set{Stores: []Store{{Name: names[0]}, {Name: names[1]}}}
	damage := func(t *testing.T, dir string) string {
		t.Helper()
		for _, name := range names {
			write(t, filepath.Join(dir, name), damagedText(name))
		}
		return dir
	}
	inSnapshot := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		for _, name := range names {
			writeStore(t, filepath.Join(dir, name), older)
		}
		d, _ := mustBegin(t, dir, both)
		take(t, d, names...)
		return damage(t, dir)
	}
	inFormer := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		for _, name := range names {
			writeStore(t, filepath.Join(dir, name+".snapshot"), older)
		}
		return damage(t, dir)
	}
	for what, c := range map[string]struct {
		lay  func(t *testing.T) string
		sets []Set
	}{
		"one start, a former snapshot each": {inFormer, []Set{former}},
		"one start, one snapshot":           {inSnapshot, []Set{both}},
		"a start each, a former snapshot":   {inFormer, []Set{{Stores: former.Stores[:1]}, {Stores: former.Stores[1:]}}},
		"a start each, one snapshot":        {inSnapshot, []Set{{Stores: both.Stores[:1]}, {Stores: both.Stores[1:]}}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			dir := c.lay(t)
			for range 2 { // the second time it is told again
				for _, set := range c.sets {
					_, got := mustBegin(t, dir, set)
					for _, d := range got {
						if !d.SetAside {
							t.Errorf("%s: %v, not set aside", d.Name, d.Reason)
						}
					}
				}
				for _, name := range names {
					if asideText(t, dir, name) != damagedText(name) {
						t.Errorf("the damaged %s is gone", name)
					}
				}
			}
		})
	}
	t.Run("the next restore of one", func(t *testing.T) {
		t.Parallel()
		dir := inSnapshot(t)
		mustBegin(t, dir, both)
		write(t, filepath.Join(dir, node), damagedText("a second time"))
		mustBegin(t, dir, both)
		if asideText(t, dir, node) != damagedText("a second time") || asideText(t, dir, names[1]) != damagedText(names[1]) {
			t.Error("want the last damaged file of each")
		}
	})
	t.Run("cut short", func(t *testing.T) {
		t.Parallel()
		var steps []string
		if _, _, err := begin(t.Context(), inFormer(t), former, func(s string) bool { steps = append(steps, s); return false }); err != nil {
			t.Fatal(err)
		}
		for i := range steps {
			dir := inFormer(t)
			n := 0
			if _, _, err := begin(t.Context(), dir, former, func(string) bool { n++; return n == i+1 }); err == nil {
				t.Fatalf("%s: it was not cut", steps[i])
			}
			endProcess(t, dir)
			mustBegin(t, dir, former)
			for _, name := range names {
				if asideText(t, dir, name) != damagedText(name) {
					t.Errorf("cut before %q: the damaged %s is gone", steps[i], name)
				}
			}
			if isThere(t, filepath.Join(dir, asideNew)) {
				t.Errorf("cut before %q: %s is left", steps[i], asideNew)
			}
		}
	})
}

// A store whose lock cannot be had keeps none of the others down, and is the daemon's own
// again once it can. Where a snapshot is to restore it, the start waits for that.
func TestAStoreThatCannotBeLockedIsRefused(t *testing.T) {
	t.Parallel()
	const other = "second.db"
	both := Set{Stores: []Store{{Name: node}, {Name: other}}}
	block := map[string]func(t *testing.T, live string) (undo func()){
		"a link that leads nowhere": func(t *testing.T, live string) func() {
			t.Helper()
			away := filepath.Join(t.TempDir(), "away")
			if err := errors.Join(os.Rename(live, away), os.Symlink(filepath.Join(filepath.Dir(live), "gone", "x.db"), live)); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := errors.Join(os.Remove(live), os.Rename(away, live)); err != nil {
					t.Fatal(err)
				}
			}
		},
		"a folder for a lock": func(t *testing.T, live string) func() {
			t.Helper()
			_ = os.Remove(live + ".lock")
			if err := os.Mkdir(live+".lock", 0o700); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Remove(live + ".lock"); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
	for what, f := range block {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			writeStore(t, filepath.Join(dir, other), older)
			mustBegin(t, dir, both)
			want := readStore(t, filepath.Join(dir, other))
			undo := f(t, filepath.Join(dir, other))
			for range 2 {
				d, got := mustBegin(t, dir, both)
				if got[0].Reason != Running || got[1].Reason != Refused || got[1].Err == nil {
					t.Errorf("%v and %v (%v), want the second one refused alone", got[0].Reason, got[1].Reason, got[1].Err)
				}
				if _, err := d.Opened(t.Context(), other); !errors.Is(err, ErrRefused) {
					t.Errorf("Opened = %v, want ErrRefused", err)
				}
			}
			undo()
			if _, got := mustBegin(t, dir, both); got[1].Reason != Running || readStore(t, filepath.Join(dir, other)) != want {
				t.Errorf("%v, want the store as it was", got[1].Reason)
			}
		})
	}
	t.Run("one that never was", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		undo := block["a folder for a lock"](t, filepath.Join(dir, other))
		d, got := mustBegin(t, dir, both)
		if entries, err := d.Entries(); got[1].Reason != Refused || err != nil || len(entries) != 1 {
			t.Errorf("%v, and the directory knows %+v, %v", got[1].Reason, entries, err)
		}
		undo()
		if _, got := mustBegin(t, dir, both); got[1].Reason != New {
			t.Errorf("%v, want %v", got[1].Reason, New)
		}
	})
	t.Run("with a snapshot to restore", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		writeStore(t, filepath.Join(dir, other), older)
		d, _ := mustBegin(t, dir, both)
		take(t, d, node, other)
		dir = archive(t, dir)
		undo := block["a folder for a lock"](t, filepath.Join(dir, other))
		if _, _, err := Begin(t.Context(), dir, both); err == nil || isThere(t, filepath.Join(dir, Marker)) {
			t.Fatalf("Begin = %v, want the restore still to come", err)
		}
		undo()
		if _, got := mustBegin(t, dir, both); got[0].Reason != Restored || got[1].Reason != Restored {
			t.Errorf("%v and %v, want both restored", got[0].Reason, got[1].Reason)
		}
	})
}

// A start of one role that was cut short after it had replaced the store leaves the damaged
// file to the start that ends it, though that of another role comes between: it is told, and
// a sealed store does not lose it.
func TestAnotherRoleStartsBetween(t *testing.T) {
	t.Parallel()
	const other = "second.db"
	first, second := Set{Stores: []Store{{Name: node}}}, Set{Stores: []Store{{Name: other}}}
	for _, step := range []string{"mark the start of " + node, "mark"} {
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		writeStore(t, filepath.Join(dir, other), older)
		d, _ := mustBegin(t, dir, Set{Stores: append(first.Stores[:1:1], second.Stores...)})
		take(t, d, node, other)
		write(t, filepath.Join(dir, node), damagedText(node))
		if _, _, err := begin(t.Context(), dir, first, func(s string) bool { return s == step }); !errors.Is(err, errInterrupted) {
			t.Fatalf("%s: %v, want it cut", step, err)
		}
		endProcess(t, dir)
		mustBegin(t, dir, second)
		if _, got := mustBegin(t, dir, first); got[0].Reason != RestoredOverDamaged || !got[0].SetAside || asideText(t, dir, node) != damagedText(node) {
			t.Errorf("cut before %q: %v, set aside %v", step, got[0].Reason, got[0].SetAside)
		}
	}
}

// Where the file system has no hard links, a start that ended before it replaced anything
// leaves a copy of the live file: it does not take the place of what was set aside before.
func TestACopyOfTheLiveFileIsNotKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	take(t, d, node)
	write(t, filepath.Join(dir, node), damagedText("first"))
	mustBegin(t, dir, one)
	write(t, filepath.Join(dir, node), damagedText("other"))
	if _, _, err := begin(t.Context(), dir, one, func(s string) bool { return s == "replace "+node }); !errors.Is(err, errInterrupted) {
		t.Fatalf("Begin = %v, want it cut", err)
	}
	endProcess(t, dir)
	linked := filepath.Join(dir, asideNew, node, node)
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	write(t, linked, damagedText("other"))
	if err := os.RemoveAll(filepath.Join(dir, Dir)); err != nil {
		t.Fatal(err)
	}
	if _, got := mustBegin(t, dir, one); asideText(t, dir, node) != damagedText("first") {
		t.Errorf("%v, and the file set aside before is gone", got[0].Reason)
	}
}

// A plain file nobody has seen is new at every start, and one a start or a backup has seen
// is missing when it is gone.
func TestAPlainFileThatNeverWas(t *testing.T) {
	t.Parallel()
	const settings = "settings.json"
	set := Set{Stores: []Store{{Name: node}}, Files: []File{{Name: settings, Check: func(b []byte) error {
		if string(b) != "{}" {
			return errors.New("damaged")
		}
		return nil
	}}}}
	begin := func(t *testing.T, dir string, want Reason) *Directory {
		t.Helper()
		d, got := mustBegin(t, dir, set)
		if got[1].Reason != want {
			t.Errorf("%v, want %v", got[1].Reason, want)
		}
		return d
	}
	for what, see := range map[string]func(t *testing.T, dir string, d *Directory){
		"seen by a start": func(t *testing.T, dir string, _ *Directory) {
			t.Helper()
			begin(t, dir, Running)
		},
		"refused by a start": func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, settings)); err != nil {
				t.Fatal(err)
			}
			take(t, d, node)
			write(t, filepath.Join(dir, settings), "damaged")
			begin(t, dir, Refused)
		},
		"refused by a backup": func(t *testing.T, dir string, d *Directory) {
			t.Helper()
			write(t, filepath.Join(dir, settings), "damaged")
			var incomplete *IncompleteError
			if err := d.Take(t.Context(), map[string]Snapshotter{node: d.Closed(node)}, set.Files); !errors.As(err, &incomplete) {
				t.Errorf("Take = %v, want the settings missed", err)
			}
		},
		"seen by a backup": func(t *testing.T, _ string, d *Directory) {
			t.Helper()
			take(t, d, node, settings)
			if err := d.Remove(); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			begin(t, dir, New)
			d := begin(t, dir, New)
			if got, err := d.Entries(); err != nil || !reflect.DeepEqual(got, []Entry{{Name: node, Store: true, There: true}}) {
				t.Errorf("Entries = %+v, %v, want the store alone", got, err)
			}
			write(t, filepath.Join(dir, settings), "{}")
			see(t, dir, d)
			if err := os.Remove(filepath.Join(dir, settings)); err != nil {
				t.Fatal(err)
			}
			begin(t, dir, Missing)
			begin(t, dir, Missing)
		})
	}
}

// What a host deleted without a Forget is an entry that is not there, until it gives it up.
func TestEntries(t *testing.T) {
	t.Parallel()
	const gone, file = "gone.db", "settings.json"
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	writeStore(t, filepath.Join(dir, gone), older)
	write(t, filepath.Join(dir, file), "{}")
	mustBegin(t, dir, Set{Stores: []Store{{Name: node}, {Name: gone}}, Files: []File{{Name: file}}})
	if err := os.Remove(filepath.Join(dir, gone)); err != nil {
		t.Fatal(err)
	}
	d, _ := mustBegin(t, dir, one)
	all := []Entry{{Name: gone, Store: true}, {Name: node, Store: true, There: true}, {Name: file, There: true}}
	if got, err := d.Entries(); err != nil || !reflect.DeepEqual(got, all) {
		t.Errorf("Entries = %+v, %v, want %+v", got, err, all)
	}
	if err := d.Forget(gone); err != nil {
		t.Fatal(err)
	}
	if got, err := d.Entries(); err != nil || !reflect.DeepEqual(got, all[1:]) {
		t.Errorf("after Forget: %+v, %v, want %+v", got, err, all[1:])
	}
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Entries(); !errors.Is(err, ErrNotBegun) {
		t.Errorf("without the marker: %v, want ErrNotBegun", err)
	}
}

// CheckName says beforehand what a start would refuse the whole set for.
func TestCheckName(t *testing.T) {
	t.Parallel()
	for name, good := range map[string]bool{node: true, "a.json": true, "a.lock": false, Marker: false, SetAside + "-1.db": false, asideID: false, "a/b.db": false} {
		err := CheckName(name)
		_, _, beginErr := Begin(t.Context(), t.TempDir(), Set{Stores: []Store{{Name: name}}})
		if (err == nil) != good || errors.Is(err, ErrName) == good || errors.Is(beginErr, ErrName) == good {
			t.Errorf("%q: %v, and Begin = %v", name, err, beginErr)
		}
	}
}
