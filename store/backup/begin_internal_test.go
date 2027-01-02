// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

const node = "node.db"

var (
	older = content{"snapshot", 1000}
	newer = content{"live", 2000}
	one   = Set{Stores: []Store{{Name: node, Former: node + ".snapshot"}}}
)

// snapshotBeside makes dir one in which a backup of the store with older stands, whose
// live store went on to newer.
func snapshotBeside(t *testing.T, dir string) {
	t.Helper()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	take(t, d, node)
	writeStore(t, filepath.Join(dir, node), newer)
}

// editManifest changes the manifest of the snapshot in dir.
func editManifest(t *testing.T, dir string, edit func(*manifest)) {
	t.Helper()
	s, err := readSnapshot(dir)
	if err != nil || s == nil || s.err != nil {
		t.Fatalf("the snapshot: %+v, %v", s, err)
	}
	edit(&s.manifest)
	if err := writeManifest(s.dir, s.manifest); err != nil {
		t.Fatal(err)
	}
}

// signed brings the manifest in line with what lies in the snapshot, as if the file had
// been like that when it was taken.
func signed(t *testing.T, dir string) {
	t.Helper()
	editManifest(t, dir, func(m *manifest) {
		for i := range m.Files {
			var err error
			if m.Files[i].Size, m.Files[i].SHA256, err = hashFile(t.Context(), filepath.Join(dir, Dir, m.Files[i].Name)); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestBeginDecides is the decision table: what lies in the directory, and what the store
// starts from.
func TestBeginDecides(t *testing.T) {
	t.Parallel()
	live := func(dir string) string { return filepath.Join(dir, node) }
	snap := func(dir string) string { return filepath.Join(dir, Dir, node) }
	former := func(dir string) string { return filepath.Join(dir, node+".snapshot") }
	unmark := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
			t.Fatal(err)
		}
	}
	running := func(t *testing.T, dir string) {
		t.Helper()
		writeStore(t, live(dir), newer)
		mustBegin(t, dir, one)
	}
	drop := func(t *testing.T, file string) {
		t.Helper()
		for _, f := range []string{file, file + "-wal", file + "-shm"} {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	empty := func(t *testing.T, file string) { t.Helper(); drop(t, file); write(t, file, "") }

	for name, tc := range map[string]struct {
		lay    func(t *testing.T, dir string)
		source Source
		reason Reason
		want   content // zero: no store
		aside  bool
		keeps  bool // Opened does not remove the snapshot, as the store never opens
	}{
		"marker, no snapshot":        {lay: running, source: Live, reason: Running, want: newer},
		"marker, snapshot, live":     {lay: snapshotBeside, source: Live, reason: SnapshotLeft, want: newer},
		"marker, bad snapshot, live": {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); tear(t, snap(dir)) }, source: Live, reason: SnapshotLeft, want: newer},
		"marker, no manifest, live": {
			lay: func(t *testing.T, dir string) {
				t.Helper()
				snapshotBeside(t, dir)
				drop(t, filepath.Join(dir, Dir, manifestName))
			},
			source: Live, reason: SnapshotLeft, want: newer,
		},
		"marker, snapshot, no live":      {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); drop(t, live(dir)) }, source: Snapshot, reason: RestoredInPlace, want: older},
		"marker, snapshot, live empty":   {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); empty(t, live(dir)) }, source: Snapshot, reason: RestoredInPlace, want: older},
		"marker, snapshot, live damaged": {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); tear(t, live(dir)) }, source: Snapshot, reason: RestoredOverDamaged, want: older, aside: true},
		"marker, bad snapshot, no live": {lay: func(t *testing.T, dir string) {
			t.Helper()
			snapshotBeside(t, dir)
			tear(t, snap(dir))
			drop(t, live(dir))
		}, reason: Refused, keeps: true},
		"marker, both damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			snapshotBeside(t, dir)
			tear(t, snap(dir))
			tear(t, live(dir))
		}, reason: Refused, keeps: true},
		"marker, not in it, live damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			snapshotBeside(t, dir)
			notInIt(t, dir)
			tear(t, live(dir))
		}, reason: Refused, keeps: true},
		"marker, not in it, no live": {lay: func(t *testing.T, dir string) {
			t.Helper()
			snapshotBeside(t, dir)
			notInIt(t, dir)
			drop(t, live(dir))
		}, reason: Refused, keeps: true},
		"marker, nothing":    {lay: func(t *testing.T, dir string) { t.Helper(); running(t, dir); drop(t, live(dir)) }, reason: Missing},
		"marker, live empty": {lay: func(t *testing.T, dir string) { t.Helper(); running(t, dir); empty(t, live(dir)) }, reason: Missing},

		"restored":            {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); unmark(t, dir) }, source: Snapshot, reason: Restored, want: older, aside: true},
		"restored, live torn": {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); unmark(t, dir); tear(t, live(dir)) }, source: Snapshot, reason: Restored, want: older, aside: true},
		"restored, no live":   {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); unmark(t, dir); drop(t, live(dir)) }, source: Snapshot, reason: Restored, want: older},
		"restored, not in it": {lay: func(t *testing.T, dir string) { t.Helper(); snapshotBeside(t, dir); notInIt(t, dir); unmark(t, dir) }, source: Live, reason: NotInSnapshot, want: newer},
		"restored, torn and in no snapshot": {lay: func(t *testing.T, dir string) {
			t.Helper()
			snapshotBeside(t, dir)
			notInIt(t, dir)
			unmark(t, dir)
			tear(t, live(dir))
		}, reason: Refused, keeps: true},
		"at rest, torn": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, live(dir), newer)
			zeroLastPage(t, live(dir))
		}, reason: Refused, keeps: true},
		"at rest": {lay: func(t *testing.T, dir string) { t.Helper(); writeStore(t, live(dir), newer) }, source: Live, reason: AtRest, want: newer},
		"new":     {lay: func(*testing.T, string) {}, reason: New},

		"former, no live": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			drop(t, former(dir)+"-wal")
			drop(t, former(dir)+"-shm")
		}, source: FormerSnapshot, reason: RestoredFormer, want: older},
		"former, live empty": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			drop(t, former(dir)+"-wal")
			empty(t, live(dir))
		}, source: FormerSnapshot, reason: RestoredFormer, want: older},
		"former, marker, no live": {
			lay: func(t *testing.T, dir string) {
				t.Helper()
				running(t, dir)
				drop(t, live(dir))
				writeStore(t, former(dir), older)
				drop(t, former(dir)+"-wal")
			},
			source: FormerSnapshot, reason: RestoredFormer, want: older,
		},
		"former, live": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			writeStore(t, live(dir), newer)
		}, source: Live, reason: SnapshotLeft, want: newer},
		"former, live damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			drop(t, former(dir)+"-wal")
			writeStore(t, live(dir), newer)
			tear(t, live(dir))
		}, source: FormerSnapshot, reason: RestoredFormerOverDamaged, want: older, aside: true},
		"former, live damaged later": {lay: func(t *testing.T, dir string) {
			t.Helper()
			running(t, dir)
			writeStore(t, former(dir), older)
			drop(t, former(dir)+"-wal")
			tear(t, live(dir))
		}, source: FormerSnapshot, reason: RestoredFormerOverDamaged, want: older, aside: true},
		"former damaged, live damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			tear(t, former(dir))
			writeStore(t, live(dir), newer)
			tear(t, live(dir))
		}, reason: Refused, keeps: true},
		"former damaged, no live": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			tear(t, former(dir))
		}, reason: Refused, keeps: true},
		"former of a newer release, live damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			writeStore(t, former(dir), older)
			ofANewerRelease(t, former(dir))
			drop(t, former(dir)+"-wal")
			writeStore(t, live(dir), newer)
			tear(t, live(dir))
		}, reason: Refused, keeps: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.lay(t, dir)
			before := tree(t, dir)
			marked := isThere(t, filepath.Join(dir, Marker))
			var had content
			if tc.source == Live {
				had = readStore(t, live(dir))
			}
			d, decisions := mustBegin(t, dir, one)
			if len(decisions) == 0 {
				t.Fatalf("decisions: %+v", decisions)
			}
			got := decisions[0]
			if got.Source != tc.source || got.Reason != tc.reason || got.SetAside != tc.aside || (got.Err != nil) != (tc.reason == Refused) {
				t.Fatalf("decision %+v (%v, %v), want %v, %v", got, got.Source, got.Reason, tc.source, tc.reason)
			}
			if tc.reason == Refused {
				if _, err := d.Opened(t.Context(), node); !errors.Is(err, ErrRefused) {
					t.Errorf("Opened = %v, want ErrRefused", err)
				}
				after := tree(t, dir)
				delete(after, Marker)
				delete(after, "other.db") // the snapshot has it, and it starts
				delete(before, Marker)
				sameTree(t, "a refused store", after, before)
				if _, again := mustBegin(t, dir, one); again[0].Reason != Refused {
					t.Errorf("the next start: %v, want it refused again", again[0].Reason)
				}
				return
			}
			if tc.want == (content{}) {
				return
			}
			c := readStore(t, live(dir))
			if c.value != tc.want.value {
				t.Errorf("the store holds %q, want %q", c.value, tc.want.value)
			}
			// Without the marker the live store may be an older one.
			if tc.source == Live && !marked {
				had.event += raised
			}
			if tc.source == Live && c != had || tc.aside && !strings.Contains(name, "torn") && !strings.Contains(name, "damaged") && c.event <= newer.event {
				t.Errorf("the event number is %d, want it above %d", c.event, tc.want.event)
			}
			if aside := isThere(t, filepath.Join(dir, SetAside, node, node)); aside != tc.aside {
				t.Errorf("the former store is set aside: %v, want %v", aside, tc.aside)
			}
			for _, it := range decisions {
				opened(t, d, it.Name)
			}
			for _, left := range []string{Dir, dirOld, node + ".snapshot"} {
				if isThere(t, filepath.Join(dir, left)) {
					t.Errorf("%s is there after the store opened", left)
				}
			}
			_, again := mustBegin(t, dir, one)
			if again[0].Reason != Running {
				t.Errorf("the next start: %v, want %v", again[0].Reason, Running)
			}
		})
	}
}

// notInIt takes the store out of the snapshot and puts another in.
func notInIt(t *testing.T, dir string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, Dir, node), filepath.Join(dir, Dir, "other.db")); err != nil {
		t.Fatal(err)
	}
	editManifest(t, dir, func(m *manifest) { m.Files[0].Name = "other.db" })
}

// A directory that came out of an archive whose snapshot is not the one a backup wrote
// is refused as it is, and nothing in it moves.
func TestBeginRefusesASnapshotThatDoesNotMatch(t *testing.T) {
	t.Parallel()
	file := func(dir string) string { return filepath.Join(dir, Dir, node) }
	for name, tc := range map[string]struct {
		lay func(t *testing.T, dir string)
		is  error
	}{
		"no manifest": {lay: func(t *testing.T, dir string) { t.Helper(); _ = os.Remove(filepath.Join(dir, Dir, manifestName)) }, is: fs.ErrNotExist},
		"half a manifest": {lay: func(t *testing.T, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, Dir, manifestName), `{"format":1,"fil`)
		}},
		"another format": {lay: func(t *testing.T, dir string) { t.Helper(); editManifest(t, dir, func(m *manifest) { m.Format = 2 }) }},
		"another size": {lay: func(t *testing.T, dir string) {
			t.Helper()
			editManifest(t, dir, func(m *manifest) { m.Files[0].Size++ })
		}},
		"another hash": {lay: func(t *testing.T, dir string) {
			t.Helper()
			editManifest(t, dir, func(m *manifest) { m.Files[0].SHA256 = strings.Repeat("0", 64) })
		}},
		"a missing file":   {lay: func(t *testing.T, dir string) { t.Helper(); _ = os.Remove(file(dir)) }, is: fs.ErrNotExist},
		"an empty file":    {lay: func(t *testing.T, dir string) { t.Helper(); write(t, file(dir), ""); signed(t, dir) }, is: store.ErrSnapshotUnsound},
		"a truncated file": {lay: func(t *testing.T, dir string) { t.Helper(); tear(t, file(dir)); signed(t, dir) }, is: store.ErrSnapshotUnsound},
		"a log beside it":  {lay: func(t *testing.T, dir string) { t.Helper(); write(t, file(dir)+"-wal", "x") }},
		"a newer release": {lay: func(t *testing.T, dir string) {
			t.Helper()
			db := openStore(t, file(dir))
			if _, err := db.Exec(`UPDATE matter_metadata SET value = value + 1 WHERE key = 'store.schema_version'`); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			_ = os.Remove(file(dir) + "-wal")
			signed(t, dir)
		}, is: store.ErrSchemaNewer},
		"a path out of the folder": {lay: func(t *testing.T, dir string) {
			t.Helper()
			editManifest(t, dir, func(m *manifest) { m.Files[0].Name = "../" + node })
		}, is: ErrName},
		"a name twice": {lay: func(t *testing.T, dir string) {
			t.Helper()
			editManifest(t, dir, func(m *manifest) { m.Files = append(m.Files, m.Files[0]) })
		}},
		"a file in the folder's place": {lay: func(t *testing.T, dir string) {
			t.Helper()
			_ = os.RemoveAll(filepath.Join(dir, Dir))
			write(t, filepath.Join(dir, Dir), "x")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			snapshotBeside(t, dir)
			tc.lay(t, dir)
			if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
				t.Fatal(err)
			}
			before := tree(t, dir)
			_, _, err := Begin(t.Context(), dir, one)
			if !errors.Is(err, ErrMismatch) || tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("Begin = %v, want ErrMismatch and %v", err, tc.is)
			}
			sameTree(t, "a refused directory", tree(t, dir), before)
		})
	}
}

// The plain files of the set are of the moment of the stores: a snapshot that wins does
// so for both, and for what the host did not name.
func TestPlainFilesFollowTheStores(t *testing.T) {
	t.Parallel()
	valid := func(b []byte) error {
		if !json.Valid(b) {
			return errors.New("not JSON")
		}
		return nil
	}
	set := Set{Stores: []Store{{Name: node}}, Files: []File{{Name: "settings.json", Check: valid}, {Name: "none.json"}}}
	lay := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		writeStore(t, filepath.Join(dir, "second.db"), older)
		write(t, filepath.Join(dir, "settings.json"), `{"n":1}`)
		d, _ := mustBegin(t, dir, set)
		take(t, d, node, "second.db", "settings.json")
		write(t, filepath.Join(dir, "settings.json"), `{"n":2}`)
		writeStore(t, filepath.Join(dir, node), newer)
		return dir
	}
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		dir := archive(t, lay(t))
		write(t, filepath.Join(dir, "settings.json"), `{"n":`) // torn
		_, got := mustBegin(t, dir, set)
		if read(t, filepath.Join(dir, "settings.json")) != `{"n":1}` || got[1].Reason != Restored || !got[1].SetAside {
			t.Errorf("the settings are %s, %+v", read(t, filepath.Join(dir, "settings.json")), got[1])
		}
		if got[2].Reason != New {
			t.Errorf("a file that never was: %v, want %v", got[2].Reason, New)
		}
		if len(got) != 4 || got[3].Name != "second.db" || !got[3].Store || got[3].Reason != Restored {
			t.Errorf("a store the host did not name: %+v", got[3:])
		}
		if read(t, filepath.Join(dir, SetAside, "settings.json", "settings.json")) != `{"n":` {
			t.Error("the former settings are not set aside")
		}
	})
	t.Run("damaged in place", func(t *testing.T) {
		t.Parallel()
		dir := lay(t)
		write(t, filepath.Join(dir, "settings.json"), `{"n":`)
		_, got := mustBegin(t, dir, set)
		if read(t, filepath.Join(dir, "settings.json")) != `{"n":1}` || got[1].Reason != RestoredOverDamaged {
			t.Errorf("the settings are %s, %v", read(t, filepath.Join(dir, "settings.json")), got[1].Reason)
		}
		if got[0].Reason != SnapshotLeft || readStore(t, filepath.Join(dir, node)) != newer {
			t.Errorf("the store beside them: %v", got[0].Reason)
		}
		if got[2].Reason != Missing {
			t.Errorf("a file that never was: %v, want %v", got[2].Reason, Missing)
		}
	})
	t.Run("sound in place", func(t *testing.T) {
		t.Parallel()
		dir := lay(t)
		_, got := mustBegin(t, dir, set)
		if read(t, filepath.Join(dir, "settings.json")) != `{"n":2}` || got[1].Reason != SnapshotLeft {
			t.Errorf("the settings are %s, %v", read(t, filepath.Join(dir, "settings.json")), got[1].Reason)
		}
	})
	t.Run("the kind changed", func(t *testing.T) {
		t.Parallel()
		dir := archive(t, lay(t))
		if _, _, err := Begin(t.Context(), dir, Set{Stores: []Store{{Name: "settings.json"}}}); !errors.Is(err, ErrMismatch) {
			t.Errorf("Begin = %v, want ErrMismatch", err)
		}
	})
}

// Wherever a start is cut, the next one ends in the same store, with no number below
// those it had, and with the store from before the restore set aside.
func TestAStartCutAtEachStep(t *testing.T) {
	t.Parallel()
	for name, lay := range map[string]func(t *testing.T) string{
		"restored": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			snapshotBeside(t, dir)
			return archive(t, dir)
		},
		"at rest": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			return dir
		},
		"no live store": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			snapshotBeside(t, dir)
			for _, f := range []string{node, node + "-wal", node + "-shm"} {
				_ = os.Remove(filepath.Join(dir, f))
			}
			return archive(t, dir)
		},
		"damaged in place": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			snapshotBeside(t, dir)
			tear(t, filepath.Join(dir, node))
			return dir
		},
		"former over damaged": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node+".snapshot"), older)
			dropStore(t, dir, node+".snapshot", "-wal", "-shm")
			writeStore(t, filepath.Join(dir, node), newer)
			tear(t, filepath.Join(dir, node))
			return dir
		},
		"former over damaged in place": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), newer)
			mustBegin(t, dir, one)
			writeStore(t, filepath.Join(dir, node+".snapshot"), older)
			dropStore(t, dir, node+".snapshot", "-wal", "-shm")
			tear(t, filepath.Join(dir, node))
			return dir
		},
		"at rest in place": func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			mustBegin(t, dir, Set{})
			writeStore(t, filepath.Join(dir, node), older)
			return dir
		},
		"older over damaged": func(t *testing.T) string {
			t.Helper()
			dir := carried(t)
			editManifest(t, dir, func(m *manifest) {
				m.Files = slices.DeleteFunc(m.Files, func(e manifestEntry) bool { return e.Name != node })
			})
			tear(t, filepath.Join(dir, node))
			return archive(t, dir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var all []string
			uncut := lay(t)
			_, whole, err := begin(t.Context(), uncut, one, func(step string) bool { all = append(all, step); return false })
			if err != nil {
				t.Fatal(err)
			}
			want := readStore(t, filepath.Join(uncut, node))
			if len(all) < 6 && !strings.HasPrefix(name, "at rest") {
				t.Fatalf("the steps are %v: the test does not see those of store.Restore", all)
			}
			for i, step := range all {
				t.Run(step, func(t *testing.T) {
					t.Parallel()
					dir := lay(t)
					former := tree(t, dir)[node]
					n := 0
					if _, _, err := begin(t.Context(), dir, one, func(string) bool { n++; return n == i+1 }); err == nil {
						t.Fatal("the start was not cut")
					}
					d, got := mustBegin(t, dir, one)
					if got[0].Err != nil {
						t.Fatal(got[0].Err)
					}
					// A raise changes nothing but the numbers, and is not told twice.
					raisedOnly := whole[0].Source == Live && step == "keep what is set aside"
					if !raisedOnly && (got[0].Reason != whole[0].Reason || got[0].Source != whole[0].Source || got[0].SetAside != whole[0].SetAside) {
						t.Errorf("the start after it tells %+v, and one that was not cut %+v", got[0], whole[0])
					}
					c := readStore(t, filepath.Join(dir, node))
					if c.value != older.value || c.event <= older.event {
						t.Errorf("the store is %+v, want that of the snapshot %+v with a higher number", c, older)
					}
					if c.event != want.event {
						t.Errorf("the event number is %d, and %d after a start that was not cut", c.event, want.event)
					}
					if name == "restored" && c.event <= newer.event {
						t.Errorf("the event number is %d, below the %d of the store it replaced", c.event, newer.event)
					}
					aside := filepath.Join(dir, SetAside, node, node)
					if strings.HasPrefix(name, "at rest") || name == "no live store" {
						if isThere(t, filepath.Join(dir, SetAside)) {
							t.Error("something is set aside that was never replaced")
						}
					} else if name == "restored" {
						if got := readStore(t, aside); got != newer {
							t.Errorf("set aside is %+v, want the store from before the restore %+v", got, newer)
						}
					} else if read(t, aside) != former {
						t.Error("set aside is not the store from before the restore")
					}
					if isThere(t, filepath.Join(dir, asideNew)) {
						t.Errorf("%s is left", asideNew)
					}
					opened(t, d, node)
					if _, again := mustBegin(t, dir, one); again[0].Reason != Running {
						t.Errorf("the start after it: %v", again[0].Reason)
					}
				})
			}
		})
	}
}

// A second restore replaces what the first set aside, a start without one does not.
func TestTheLastRestoreIsSetAside(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	snapshotBeside(t, dir)
	dir = archive(t, dir)
	d, _ := mustBegin(t, dir, one)
	opened(t, d, node)
	mustBegin(t, dir, one)
	if got := readStore(t, filepath.Join(dir, SetAside, node, node)); got != newer {
		t.Fatalf("set aside is %+v, want %+v", got, newer)
	}
	take(t, d, node)
	third := content{"third", 900000}
	writeStore(t, filepath.Join(dir, node), third)
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	mustBegin(t, dir, one)
	if got := readStore(t, filepath.Join(dir, SetAside, node, node)); got != third {
		t.Errorf("set aside is %+v, want %+v", got, third)
	}
}

// A store that is open is not decided on, in this process or another.
func TestBeginRefusesAnOpenStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := openStore(t, filepath.Join(dir, node))
	defer func() { _ = db.Close() }()
	fill(t, db, newer)
	if _, _, err := Begin(t.Context(), dir, one); !errors.Is(err, store.ErrLocked) {
		t.Errorf("Begin = %v, want ErrLocked", err)
	}
	if isThere(t, filepath.Join(dir, Marker)) {
		t.Error("a refused start left the marker")
	}
}

func TestBeginRefusesNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"", ".", "..", "a/b.db", `a\b.db`, "/a.db", Marker, Dir, SetAside, asideNew, BeforeMigration, manifestName,
		"a.db-wal", "a.db-shm", "a.db-journal", "a.db.lock", "a.db.pid", "a.db.restore-pending", "a.db.tmp-1", "a.db.part-1",
	} {
		for _, set := range []Set{{Stores: []Store{{Name: name}}}, {Files: []File{{Name: name}}}} {
			if _, _, err := Begin(t.Context(), t.TempDir(), set); !errors.Is(err, ErrName) {
				t.Errorf("Begin with %q = %v, want ErrName", name, err)
			}
		}
	}
	for _, set := range []Set{
		{Stores: []Store{{Name: node}, {Name: node}}},
		{Stores: []Store{{Name: node}}, Files: []File{{Name: node}}},
		{Stores: []Store{{Name: node, Former: node}}},
		{Stores: []Store{{Name: node, Former: "../x"}}},
	} {
		if _, _, err := Begin(t.Context(), t.TempDir(), set); !errors.Is(err, ErrName) {
			t.Errorf("Begin with %+v = %v, want ErrName", set, err)
		}
	}
}

// The daemon's own directory is read at a start; written are the name of the start alone,
// into the store and the marker.
func TestAnOrdinaryStartWritesItsNameAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), newer)
	mustBegin(t, dir, one)
	before := tree(t, dir)
	marked, _, err := readMark(filepath.Join(dir, Marker))
	if err != nil {
		t.Fatal(err)
	}
	had := readStore(t, filepath.Join(dir, node))
	_, got := mustBegin(t, dir, one)
	now, _, err := readMark(filepath.Join(dir, Marker))
	if err != nil {
		t.Fatal(err)
	}
	if id := now.Started[node]; id == "" || id == marked.Started[node] {
		t.Errorf("the start has the name %q, after %q", id, marked.Started[node])
	}
	now.Started = marked.Started
	if c := readStore(t, filepath.Join(dir, node)); c != had || !now.done().equal(marked.done()) {
		t.Errorf("an ordinary start made %+v of %+v, and %+v of the marker %+v", c, had, now, marked)
	}
	after := tree(t, dir)
	for _, written := range []string{node, Marker} {
		after[written] = before[written]
	}
	sameTree(t, "an ordinary start", after, before)
	if d := got[0]; d.Copy != "" || d.CopyErr != nil || d.SetAside {
		t.Errorf("decision %+v", d)
	}
}

// A start whose context ends leaves the directory to the next one.
func TestBeginEndsWithItsContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	snapshotBeside(t, dir)
	dir = archive(t, dir)
	before := tree(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Begin(ctx, dir, one); !errors.Is(err, context.Canceled) {
		t.Errorf("Begin = %v, want the end of its context", err)
	}
	sameTree(t, "a cancelled start", tree(t, dir), before)
}

// Reasons and sources read as words in a log.
func TestReasonsHaveNames(t *testing.T) {
	t.Parallel()
	var names []string
	for r := New; r <= Refused; r++ {
		names = append(names, r.String())
	}
	for s := None; s <= FormerSnapshot; s++ {
		names = append(names, s.String())
	}
	if slices.Contains(names, "") {
		t.Errorf("names: %q", names)
	}
}

// What a start did is told by the next one as long as no store was told to have opened: the
// host of the first may never have heard. The damaged file of a sealed store stays until
// then, and for the process that tells of it.
func TestAReplacementIsToldUntilTheStoreOpened(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live, set := filepath.Join(dir, node), Set{Stores: one.Stores, Files: []File{{Name: settings}}}
	writeStore(t, live, older)
	sealed(t, live)
	write(t, filepath.Join(dir, settings), "{}")
	d, _ := mustBegin(t, dir, set)
	take(t, d, node, settings)
	tear(t, live)
	damaged := read(t, live)
	if err := os.Remove(filepath.Join(dir, settings)); err != nil {
		t.Fatal(err)
	}
	endProcess(t, dir)
	if _, _, err := begin(t.Context(), dir, set, func(s string) bool { return s == "keep what is set aside" }); !errors.Is(err, errInterrupted) {
		t.Fatalf("Begin = %v, want it cut", err)
	}
	aside := filepath.Join(dir, SetAside, node, node)
	var event uint64
	for i := range 3 {
		var got []Decision
		d, got = mustBegin(t, dir, set)
		if it := got[0]; it.Reason != RestoredOverDamaged || it.Source != Snapshot || !it.SetAside || !it.AsideInClear || len(it.Dropped) != 0 {
			t.Errorf("start %d: %+v, want the restore told", i, it)
		}
		if it := got[1]; it.Reason != RestoredInPlace || it.Source != Snapshot || it.SetAside {
			t.Errorf("start %d: %+v, want the restore told", i, it)
		}
		if !isThere(t, aside) || read(t, aside) != damaged {
			t.Fatal("the damaged file is gone")
		}
		if n := readStore(t, live).event; i > 0 && n != event {
			t.Errorf("start %d: the event number went from %d to %d", i, event, n)
		} else {
			event = n
		}
	}
	opened(t, d, node)
	if _, got := beginBeside(t, dir, set); got[0].Reason != Running || got[1].Reason != Running || !isThere(t, aside) {
		t.Errorf("once the store opened: %+v, want it running and the file aside", got)
	}
	if _, got := mustBegin(t, dir, set); got[0].Reason != Running || len(got[0].Dropped) != 1 || isThere(t, aside) {
		t.Errorf("the next process: %+v, want the file dropped", got[0])
	}
}
