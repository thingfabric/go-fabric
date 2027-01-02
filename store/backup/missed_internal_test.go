// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

const (
	second   = "second.db"
	third    = "third.db"
	settings = "settings.json"
)

var three = Set{Stores: []Store{{Name: node, Former: node + ".snapshot"}, {Name: second}, {Name: third}}}

// threeStores begins a directory with three stores that hold older.
func threeStores(t *testing.T) (string, *Directory) {
	t.Helper()
	dir := t.TempDir()
	for _, s := range three.Stores {
		writeStore(t, filepath.Join(dir, s.Name), older)
	}
	d, _ := mustBegin(t, dir, three)
	return dir, d
}

func closedOf(d *Directory, names ...string) map[string]Snapshotter {
	stores := map[string]Snapshotter{}
	for _, n := range names {
		stores[n] = d.Closed(n)
	}
	return stores
}

// carried is a directory with a snapshot of three stores in which the one of node is that
// of an earlier backup, for the store was torn; the others went on to newer. The live
// store of node is whole again, with newer.
func carried(t *testing.T) string {
	t.Helper()
	dir, d := threeStores(t)
	take(t, d, node, second, third)
	for _, n := range []string{second, third} {
		writeStore(t, filepath.Join(dir, n), newer)
	}
	tear(t, filepath.Join(dir, node))
	if missed := missedBy(t, d, closedOf(d, node, second, third), nil); len(missed) != 1 || missed[0].Name != node || missed[0].Kept.IsZero() {
		t.Fatalf("missed %+v, want the store and its older copy kept", missed)
	}
	if err := os.Remove(filepath.Join(dir, node)); err != nil {
		t.Fatal(err)
	}
	writeStore(t, filepath.Join(dir, node), newer)
	return dir
}

// decisionOf is what was decided about the file name.
func decisionOf(t *testing.T, decisions []Decision, name string) Decision {
	t.Helper()
	i := slices.IndexFunc(decisions, func(d Decision) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("no decision about %s in %+v", name, decisions)
	}
	return decisions[i]
}

// One damaged store does not keep the others from their backup, and the host learns its
// name. The archive starts with the others; the damaged one is refused, whether the host
// names it or not.
func TestADamagedStoreIsMissed(t *testing.T) {
	t.Parallel()
	for how, damage := range map[string]func(*testing.T, string){"torn": tear, "a torn page": zeroLastPage} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			dir, d := threeStores(t)
			damage(t, filepath.Join(dir, second))
			write(t, filepath.Join(dir, settings), "{")
			bad := errors.New("not JSON")
			missed := missedBy(t, d, closedOf(d, node, second, third), []File{{Name: settings, Check: func([]byte) error { return bad }}})
			if !slices.Equal(namesOf(missed), []string{second, settings}) {
				t.Fatalf("missed %+v, want the damaged store and file", missed)
			}
			if m := missed[0]; !m.Store || m.Err == nil || !m.Kept.IsZero() {
				t.Errorf("missed: %+v", m)
			}
			if m := missed[1]; m.Store || !errors.Is(m.Err, bad) {
				t.Errorf("missed: %+v", m)
			}
			for _, set := range []Set{three, {}} {
				restored := archive(t, dir)
				_, got := mustBegin(t, restored, set)
				for _, name := range []string{node, third} {
					if it := decisionOf(t, got, name); it.Reason != Restored {
						t.Errorf("%s: %+v, want it restored", name, it)
					}
					if c := readStore(t, filepath.Join(restored, name)); c.value != older.value {
						t.Errorf("%s holds %+v", name, c)
					}
				}
				if it := decisionOf(t, got, second); it.Reason != Refused || !errors.Is(it.Err, ErrMismatch) {
					t.Errorf("the damaged store: %+v, want it refused", it)
				}
			}
			// One whose live file is gone as well is not taken for a new one.
			restored := archive(t, dir)
			_ = os.Remove(filepath.Join(restored, second))
			if _, got := mustBegin(t, restored, three); got[1].Reason != Missing {
				t.Errorf("the damaged store, gone: %+v, want it missing", got[1])
			}
			// One that is whole after all starts from its live file.
			restored = archive(t, dir)
			_ = os.Remove(filepath.Join(restored, second))
			writeStore(t, filepath.Join(restored, second), newer)
			if _, got := mustBegin(t, restored, three); got[1].Reason != NotInSnapshot {
				t.Errorf("the damaged store, whole: %+v, want its live file", got[1])
			}
		})
	}
}

// The older copy of a store the backup could not copy serves that store alone, and only
// where its live file does not.
func TestAnOlderCopyIsDecidedOnItsOwn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lay    func(t *testing.T, dir string)
		reason Reason
		value  string
		aside  bool
	}{
		"live whole":   {lay: func(*testing.T, string) {}, reason: NotInSnapshot, value: newer.value},
		"live damaged": {lay: func(t *testing.T, dir string) { t.Helper(); tear(t, filepath.Join(dir, node)) }, reason: RestoredOlder, value: older.value, aside: true},
		"live gone": {lay: func(t *testing.T, dir string) {
			t.Helper()
			_ = os.Remove(filepath.Join(dir, node))
		}, reason: RestoredOlder, value: older.value},
		"both damaged": {lay: func(t *testing.T, dir string) {
			t.Helper()
			tear(t, filepath.Join(dir, node))
			tear(t, filepath.Join(dir, Dir, node))
		}, reason: Refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := archive(t, carried(t))
			tc.lay(t, dir)
			d, got := mustBegin(t, dir, three)
			if got[0].Reason != tc.reason || got[0].SetAside != tc.aside || got[1].Reason != Restored || got[2].Reason != Restored {
				t.Fatalf("%+v, want %v and the others restored", got, tc.reason)
			}
			if !got[0].SnapshotTime.Before(got[1].SnapshotTime) {
				t.Errorf("the older copy is of %v, the snapshot of %v", got[0].SnapshotTime, got[1].SnapshotTime)
			}
			if c := readStore(t, filepath.Join(dir, second)); c.value != newer.value {
				t.Errorf("the other store holds %+v, want that of the new snapshot", c)
			}
			if tc.reason == Refused {
				return
			}
			if c := readStore(t, filepath.Join(dir, node)); c.value != tc.value || c.event < raised {
				t.Errorf("the store holds %+v, want %q with a raised number", c, tc.value)
			}
			for _, s := range three.Stores {
				opened(t, d, s.Name)
			}
			if isThere(t, filepath.Join(dir, Dir)) {
				t.Error("the snapshot stays after every store opened")
			}
		})
	}
}

// The last good copy of a damaged store outlives later backups of the others and the
// removal of their snapshot, with the time it was made; a new copy, or Forget, ends it.
func TestTheLastGoodCopyIsCarriedOver(t *testing.T) {
	t.Parallel()
	dir := carried(t)
	d, _ := mustBegin(t, dir, three)
	kept := filepath.Join(dir, Dir, node)
	s, err := readSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := s.manifest.entry(node)
	tear(t, filepath.Join(dir, node))
	for _, stores := range [][]string{{node, second}, {second, third}} { // tried again, then left out
		if missed := missedBy(t, d, closedOf(d, stores...), nil); !missed[0].Kept.Equal(first.Time) && !errors.Is(missed[0].Err, ErrLeftOut) {
			t.Errorf("a Take of %v missed %+v", stores, missed)
		}
		if s, err = readSnapshot(dir); err != nil {
			t.Fatal(err)
		}
		_, sum, err := hashFile(t.Context(), kept)
		if e, _ := s.manifest.entry(node); err != nil || sum != first.SHA256 || e.SHA256 != sum || !e.Time.Equal(first.Time) {
			t.Fatalf("after a Take of %v the copy is %+v (%s, %v), want %+v", stores, e, sum, err, first)
		}
	}
	if err := d.Remove(); err != nil {
		t.Fatal(err)
	}
	if !isThere(t, kept) || isThere(t, filepath.Join(dir, Dir, second)) {
		t.Error("Remove leaves another thing than the last copy of the damaged store")
	}
	if _, got := mustBegin(t, dir, three); got[0].Reason != RestoredOverDamaged || !got[0].SnapshotTime.Equal(first.Time) || got[1].Reason != SnapshotLeft {
		t.Errorf("the next start: %+v", got)
	}
	take(t, d, node, second, third)
	if err := d.Remove(); err != nil || isThere(t, filepath.Join(dir, Dir)) {
		t.Errorf("Remove = %v, and the snapshot stays after the store was copied anew", err)
	}
	dir = carried(t)
	d, _ = mustBegin(t, dir, three)
	if err := errors.Join(d.Forget(node), d.Remove()); err != nil || isThere(t, filepath.Join(dir, Dir)) {
		t.Errorf("%v, and the snapshot stays after the store was forgotten", err)
	}
}

// What a Take is not given is in its answer where the snapshot before it had it, whether
// the file is still there or not, and so is a copy that is given up as it is no good.
func TestWhatTheFormerSnapshotHadIsTold(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	write(t, filepath.Join(dir, settings), "{}")
	take(t, d, node, second, third, settings)
	dropStore(t, dir, third) // gone without a Forget
	_ = os.Remove(filepath.Join(dir, settings))
	tear(t, filepath.Join(dir, second))
	tear(t, filepath.Join(dir, Dir, second))
	missed := missedBy(t, d, closedOf(d, node, second), []File{{Name: settings}})
	if !slices.Equal(namesOf(missed), []string{second, third}) {
		t.Fatalf("missed %+v, want the damaged store and the one that was left out", missed)
	}
	if m := missed[0]; !m.Kept.IsZero() || !m.Dropped || errors.Is(m.Err, ErrLeftOut) {
		t.Errorf("the damaged store: %+v, want its damaged copy given up", m)
	}
	if m := missed[1]; m.Kept.IsZero() || m.Dropped || !errors.Is(m.Err, ErrLeftOut) {
		t.Errorf("the store that is gone: %+v, want its copy kept", m)
	}
	for n, want := range map[string]bool{node: true, second: false, third: true, settings: false} {
		if isThere(t, filepath.Join(dir, Dir, n)) != want {
			t.Errorf("%s is in the new snapshot: %v, want %v", n, !want, want)
		}
	}
	if err := d.Forget(third); err != nil {
		t.Fatal(err)
	}
	if got := namesOf(missedBy(t, d, closedOf(d, node, second), nil)); !slices.Equal(got, []string{second}) {
		t.Errorf("after the Forget missed are %q", got)
	}
}

// An older copy with the secrets in clear goes once the store is sealed.
func TestNoOlderCopyInClearStaysOfASealedStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clearStore(t, filepath.Join(dir, node))
	writeStore(t, filepath.Join(dir, second), older)
	set := Set{Stores: three.Stores[:2]}
	d, _ := mustBegin(t, dir, set)
	take(t, d, node, second)
	failing := closedOf(d, second)
	failing[node] = d.Closed("none.db")
	if missed := missedBy(t, d, failing, nil); missed[0].Kept.IsZero() {
		t.Fatalf("missed %+v", missed)
	}
	if got := holding(t, filepath.Join(dir, Dir), clearSecret); len(got) != 1 {
		t.Fatalf("the secret is in %v: the test cannot see a copy", got)
	}
	sealed(t, filepath.Join(dir, node))
	dropped, err := d.Opened(t.Context(), node)
	if err != nil || !slices.Contains(dropped, filepath.Join(Dir, node)) {
		t.Errorf("Opened = %v, %v", dropped, err)
	}
	if got := holding(t, dir, clearSecret); len(got) != 0 {
		t.Errorf("the secret is still in %v", got)
	}
	if s, err := readSnapshot(dir); err != nil || s.verify(t.Context(), nil) != nil || s.mismatch() != nil {
		t.Errorf("the rest of the snapshot: %+v, %v", s, err)
	}
}

// Files that are only known when the backup is made are in the snapshot and are restored
// with it, also by a start that does not name them.
func TestAFileNamedAtTakeIsRestored(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	late := filepath.Join(dir, "late.json")
	write(t, late, "1")
	take(t, d, node, second, third, "late.json")
	write(t, late, "2")
	for _, files := range [][]File{nil, {{Name: "late.json"}}} {
		restored := archive(t, dir)
		_, got := mustBegin(t, restored, Set{Stores: three.Stores, Files: files})
		if it := decisionOf(t, got, "late.json"); it.Reason != Restored || it.Store || !it.SetAside {
			t.Errorf("the file: %+v, want it restored", it)
		}
		if c := read(t, filepath.Join(restored, "late.json")); c != "1" {
			t.Errorf("the file holds %q, want that of the snapshot", c)
		}
	}
	// In the daemon's own directory a file nobody names is not looked at.
	if _, got := mustBegin(t, dir, three); len(got) != len(three.Stores) || read(t, late) != "2" {
		t.Errorf("%+v, and the file holds %q", got, read(t, late))
	}
}

// Wherever a Take ends, the next start finds one whole snapshot, the former or the new
// one, and a start from an archive made then has it or none.
func TestATakeCutAtEachStep(t *testing.T) {
	t.Parallel()
	lay := func(t *testing.T) (string, *Directory) {
		t.Helper()
		dir, d := threeStores(t)
		take(t, d, node, second, third)
		tear(t, filepath.Join(dir, node))
		for _, n := range []string{second, third} {
			writeStore(t, filepath.Join(dir, n), newer)
		}
		return dir, d
	}
	var all []string
	_, d := lay(t)
	d.steps = func(step string) bool {
		if !strings.HasPrefix(step, "read ") { // which fails that copy alone
			all = append(all, step)
		}
		return false
	}
	missedBy(t, d, closedOf(d, node, second, third), nil)
	if len(all) != 4 {
		t.Fatalf("the steps are %q", all)
	}
	for i, step := range all {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			dir, d := lay(t)
			d.steps = func(s string) bool { return s == step }
			if err := d.Take(t.Context(), closedOf(d, node, second, third), nil); !errors.Is(err, errInterrupted) {
				t.Fatalf("Take = %v, want it cut", err)
			}
			archived := archive(t, dir)
			tear(t, filepath.Join(dir, second))
			_, got := mustBegin(t, dir, three)
			if got[0].Reason != RestoredOverDamaged || got[1].Reason != RestoredOverDamaged || got[2].Reason != SnapshotLeft {
				t.Fatalf("decisions %+v", got)
			}
			want := older.value
			if i >= 2 { // the former one has given its name up
				want = newer.value
			}
			if c := readStore(t, filepath.Join(dir, second)); c.value != want {
				t.Errorf("the store holds %q, want %q", c.value, want)
			}
			if c := readStore(t, filepath.Join(dir, node)); c.value != older.value {
				t.Errorf("the damaged store holds %q, want %q", c.value, older.value)
			}
			if isThere(t, filepath.Join(dir, dirNew)) || isThere(t, filepath.Join(dir, dirOld)) {
				t.Error("a part of a snapshot is left")
			}
			if _, got := mustBegin(t, archived, three); got[1].Err != nil || got[2].Err != nil {
				t.Errorf("the archive: %+v", got)
			}
		})
	}
}

// A live store that cannot be judged is not taken for a damaged one: nothing takes its
// place.
func TestWhatIsNoDamage(t *testing.T) {
	t.Parallel()
	lay := func(t *testing.T) (dir, live string) {
		t.Helper()
		dir = t.TempDir()
		live = filepath.Join(dir, node)
		writeStore(t, filepath.Join(dir, node+".snapshot"), older)
		writeStore(t, live, newer)
		return dir, live
	}
	stays := func(t *testing.T, dir string) {
		t.Helper()
		if isThere(t, filepath.Join(dir, SetAside)) || !isThere(t, filepath.Join(dir, node+".snapshot")) {
			t.Error("the former snapshot took the place of the live store")
		}
	}
	t.Run("not to be read", func(t *testing.T) {
		t.Parallel()
		dir, live := lay(t)
		giveBack := asFolder(t, live)
		_, got := mustBegin(t, dir, one)
		if got[0].Reason != Refused || got[0].Err == nil {
			t.Errorf("%+v, want it refused", got[0])
		}
		giveBack()
		if c := readStore(t, live); c != newer {
			t.Errorf("the store is %+v, want it unchanged", c)
		}
		stays(t, dir)
	})
	t.Run("a newer release", func(t *testing.T) {
		t.Parallel()
		dir, live := lay(t)
		ofANewerRelease(t, live)
		if _, got := mustBegin(t, dir, one); got[0].Source != Live || !errors.Is(got[0].NumbersErr, store.ErrSchemaNewer) {
			t.Errorf("%+v, want the live store", got[0])
		}
		if c := readStore(t, live); c != newer {
			t.Errorf("the store is %+v, want it unchanged", c)
		}
		stays(t, dir)
	})
	t.Run("sealed", func(t *testing.T) { // which key opens it is the role's to say
		t.Parallel()
		dir, live := lay(t)
		sealed(t, live)
		if _, got := mustBegin(t, dir, one); got[0].Source != Live || got[0].Reason != SnapshotLeft {
			t.Errorf("%+v, want the live store", got[0])
		}
		if c := readStore(t, live); c.value != newer.value {
			t.Errorf("the store is %+v, want its content unchanged", c)
		}
	})
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		dir, live := lay(t)
		db := openStore(t, live)
		defer func() { _ = db.Close() }()
		if _, _, err := Begin(t.Context(), dir, one); !errors.Is(err, store.ErrLocked) {
			t.Errorf("Begin = %v, want ErrLocked", err)
		}
		stays(t, dir)
	})
}

// A copy no start could take is none, whatever its Snapshotter says, and nothing of it
// stays.
func TestACopyThatIsNotWholeIsMissed(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	stores := closedOf(d, node, second, third)
	stores[second] = func(ctx context.Context, path string) error {
		if err := d.Closed(second)(ctx, path); err != nil {
			return err
		}
		zeroLastPage(t, path)
		return os.WriteFile(path+"-journal", []byte("x"), 0o600)
	}
	if missed := missedBy(t, d, stores, nil); !slices.Equal(namesOf(missed), []string{second}) {
		t.Fatalf("missed %+v, want the torn copy", missed)
	}
	if got, want := slices.Sorted(maps.Keys(tree(t, filepath.Join(dir, Dir)))), []string{manifestName, node, third}; !slices.Equal(got, want) {
		t.Errorf("the snapshot holds %q, want %q", got, want)
	}
}

// A store or file the daemon has and that a Take is not given is missed also where no
// snapshot had it before; one that is gone is not.
func TestWhatTheMarkerListsIsToldWhenLeftOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, n := range []string{node, second, third} {
		writeStore(t, filepath.Join(dir, n), older)
	}
	write(t, filepath.Join(dir, settings), "{}")
	set := Set{Stores: three.Stores, Files: []File{{Name: settings}}}
	d, _ := mustBegin(t, dir, set)
	for range 2 {
		missed := missedBy(t, d, closedOf(d, node, second), nil)
		if !slices.Equal(namesOf(missed), []string{settings, third}) || missed[0].Store || !missed[1].Store {
			t.Fatalf("missed %+v, want the store and the file that were left out", missed)
		}
		for _, m := range missed {
			if !errors.Is(m.Err, ErrLeftOut) || !m.Kept.IsZero() || m.Dropped {
				t.Errorf("%+v, want it left out and no copy", m)
			}
		}
	}
	if _, got := mustBegin(t, archive(t, dir), set); got[2].Reason != NotInSnapshot || got[3].Reason != NotInSnapshot {
		t.Errorf("%+v, want the live ones of those", got)
	}
	dropStore(t, dir, third)
	if err := os.Remove(filepath.Join(dir, settings)); err != nil {
		t.Fatal(err)
	}
	take(t, d, node, second)
}
