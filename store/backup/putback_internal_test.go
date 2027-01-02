// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// putInPlace puts the file at copied in the place of the store name of dir, as somebody does
// by hand.
func putInPlace(t *testing.T, dir, name, copied string) {
	t.Helper()
	dropStore(t, dir, name)
	write(t, filepath.Join(dir, name), read(t, copied))
}

// An older copy that is put in the place of a listed store while the daemon is stopped is
// not taken for the store: its numbers rise, once. What the module put there itself, and
// what is the store of the last start, goes on as it is.
func TestACopyPutBackByHandIsRaised(t *testing.T) {
	t.Parallel()
	live := func(dir string) string { return filepath.Join(dir, node) }
	snapshot := func(t *testing.T, d *Directory) string {
		t.Helper()
		to := filepath.Join(t.TempDir(), "copy.db")
		if err := d.Closed(node)(t.Context(), to); err != nil {
			t.Fatal(err)
		}
		return to
	}
	for name, tc := range map[string]struct {
		lay    func(t *testing.T, dir string)
		reason Reason
		raised bool
	}{
		"the file of an earlier run": {func(t *testing.T, dir string) {
			t.Helper()
			old := copyOf(t, live(dir))
			mustBegin(t, dir, one)
			goOn(t, live(dir))
			putInPlace(t, dir, node, old)
		}, PutBack, true},
		"a snapshot of the last run": {func(t *testing.T, dir string) {
			t.Helper()
			d, _ := mustBegin(t, dir, one)
			old := snapshot(t, d)
			goOn(t, live(dir))
			putInPlace(t, dir, node, old)
		}, PutBack, true},
		"a file no start has had": {func(t *testing.T, dir string) {
			t.Helper()
			old := filepath.Join(t.TempDir(), "old.db")
			writeStore(t, old, older)
			putInPlace(t, dir, node, old)
		}, PutBack, true},
		"a file store.Restore had put there": {func(t *testing.T, dir string) {
			t.Helper()
			d, _ := mustBegin(t, dir, one)
			if err := store.Restore(t.Context(), snapshot(t, d), live(dir)); err != nil {
				t.Fatal(err)
			}
			old := copyOf(t, live(dir))
			mustBegin(t, dir, one)
			goOn(t, live(dir))
			putInPlace(t, dir, node, old)
		}, PutBack, true},
		"a copy of a start whose store never opened": {func(t *testing.T, dir string) {
			t.Helper()
			folder := filepath.Join(dir, BeforeMigration, node)
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(folder, migrating), "{}")
			old := copyOf(t, live(dir))
			d, _ := mustBegin(t, dir, one)
			opened(t, d, node)
			goOn(t, live(dir))
			putInPlace(t, dir, node, old)
		}, PutBack, true},
		"a snapshot, restored": {func(t *testing.T, dir string) {
			t.Helper()
			d, _ := mustBegin(t, dir, one)
			if err := store.Restore(t.Context(), snapshot(t, d), live(dir)); err != nil {
				t.Fatal(err)
			}
		}, Running, false},
		"the file the last run left": {func(t *testing.T, dir string) {
			t.Helper()
			putInPlace(t, dir, node, copyOf(t, live(dir)))
		}, Running, false},
		"erased by its role": {func(t *testing.T, dir string) {
			t.Helper()
			db := openStore(t, live(dir))
			if err := errors.Join(store.New(db).Erase(t.Context(), nil), db.Close()); err != nil {
				t.Fatal(err)
			}
			writeStore(t, live(dir), newer)
		}, Running, false},
		"forgotten, and opened again": {func(t *testing.T, dir string) {
			t.Helper()
			d, _ := mustBegin(t, dir, one)
			if err := d.Forget(node); err != nil {
				t.Fatal(err)
			}
			opened(t, d, node)
		}, Running, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, live(dir), newer)
			mustBegin(t, dir, one)
			tc.lay(t, dir)
			want := readStore(t, live(dir)).event
			if tc.raised {
				want += raised
			}
			for i, reason := range []Reason{tc.reason, Running, Running} {
				_, got := mustBegin(t, dir, one)
				if it := got[0]; it.Reason != reason || it.Source != Live || it.Err != nil || it.NumbersErr != nil {
					t.Errorf("start %d: %+v (%v), want %v", i, it, it.Reason, reason)
				}
				if n := readStore(t, live(dir)).event; n != want {
					t.Errorf("start %d: the event number is %d, want %d", i, n, want)
				}
			}
		})
	}
}

// A copy that is put back while a snapshot of the daemon lies there is what somebody
// wanted: it stays, raised. A damaged one is refused, or gives way to the snapshot.
func TestACopyPutBackIsChecked(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		snapshot, damaged bool
		reason            Reason
	}{
		"beside a snapshot":          {snapshot: true, reason: PutBack},
		"damaged":                    {damaged: true, reason: Refused},
		"damaged, beside a snapshot": {snapshot: true, damaged: true, reason: RestoredOverDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), newer)
			mustBegin(t, dir, one)
			old := copyOf(t, filepath.Join(dir, node))
			d, _ := mustBegin(t, dir, one)
			if tc.snapshot {
				take(t, d, node)
			}
			if tc.damaged {
				zeroLastPage(t, old)
			}
			putInPlace(t, dir, node, old)
			if _, got := mustBegin(t, dir, one); got[0].Reason != tc.reason {
				t.Errorf("%+v (%v), want %v", got[0], got[0].Reason, tc.reason)
			}
		})
	}
}

// Wherever a start ends, and however often, the next one knows the store: that of the last
// run goes on as it is, and a copy is raised once.
func TestAStartCutWhileItNamesTheStores(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		old    bool
		reason Reason
		add    uint64
	}{
		"the store":           {reason: Running},
		"an older copy of it": {old: true, reason: PutBack, add: raised},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for cut := 0; ; cut++ {
				dir := t.TempDir()
				live := filepath.Join(dir, node)
				writeStore(t, live, newer)
				mustBegin(t, dir, one)
				if tc.old {
					old := copyOf(t, live)
					mustBegin(t, dir, one)
					putInPlace(t, dir, node, old)
				}
				want := readStore(t, live).event + tc.add
				var at, last string
				var got []Decision // of the first start that got through
				for range 2 {
					left := cut
					endProcess(t, dir)
					_, through, err := begin(t.Context(), dir, one, func(step string) bool {
						left--
						if left < 0 {
							last = step
						}
						return left < 0
					})
					if err != nil && !errors.Is(err, errInterrupted) {
						t.Fatal(err)
					}
					if at == "" {
						at = last
					}
					if got == nil && err == nil {
						got = through
					}
				}
				if _, next := mustBegin(t, dir, one); got == nil {
					got = next
				}
				if at == "" {
					if cut < 2 {
						t.Errorf("a start has %d steps", cut)
					}
					return
				}
				if n := readStore(t, live).event; n != want {
					t.Errorf("cut before %q: the event number is %d, want %d", at, n, want)
				}
				// Once the marker is written the decision is through, and is not told again.
				if r := got[0].Reason; r != tc.reason && last != "keep what is set aside" {
					t.Errorf("cut before %q: %v, want %v", at, r, tc.reason)
				}
			}
		})
	}
}

// A file that came to lie there while the daemon ran, and says that it is a copy, is not
// taken for a store the daemon made.
func TestACopyIsNoStoreTheDaemonMade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), newer)
	d, _ := mustBegin(t, dir, one)
	if err := d.Closed(node)(t.Context(), filepath.Join(dir, second)); err != nil {
		t.Fatal(err)
	}
	opened(t, d, second)
	if _, got := mustBegin(t, dir, three); got[1].Name != second || got[1].Reason != AtRest {
		t.Errorf("%+v (%v), want its numbers raised", got[1], got[1].Reason)
	}
}

// An older copy beside the log a killed daemon left is refused, and both stay: played into
// the copy, the log would make a store of two moments with the name of the last start.
func TestAnOldCopyBesideALogIsRefused(t *testing.T) {
	t.Parallel()
	// killed is a directory whose daemon was killed, with a file of the run before.
	killed := func(t *testing.T, settings bool) (dir, live, old, log string, seen uint64) {
		t.Helper()
		dir = t.TempDir()
		live = filepath.Join(dir, node)
		writeStore(t, live, newer)
		mustBegin(t, dir, one)
		old = copyOf(t, live)
		mustBegin(t, dir, one)
		seen = goOn(t, live)
		db := openStore(t, live)
		if _, err := db.ExecContext(t.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		st := store.New(db)
		if err := st.SetMetadataCounter(t.Context(), store.MetadataKeyEventNumber, seen+1); err != nil {
			t.Fatal(err)
		}
		if settings {
			if err := st.SetSetting(t.Context(), valueKey, "after"); err != nil {
				t.Fatal(err)
			}
		}
		log = read(t, live+"-wal")
		file := read(t, live)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		putInPlace(t, dir, node, old)
		write(t, live, file)
		write(t, live+"-wal", log)
		return dir, live, old, log, seen + 1
	}
	t.Run("the killed store", func(t *testing.T) {
		t.Parallel()
		dir, live, _, _, seen := killed(t, true)
		_, got := mustBegin(t, dir, one)
		if c := readStore(t, live); got[0].Reason != Running || c != (content{"after", seen}) {
			t.Errorf("%+v (%v) with %+v, want the store as it was", got[0], got[0].Reason, c)
		}
	})
	for name, settings := range map[string]bool{"an older copy": true, "an older copy, and a log without the name": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, live, old, log, _ := killed(t, settings)
			write(t, live, read(t, old))
			for range 2 {
				_, got := mustBegin(t, dir, one)
				if got[0].Reason != Refused || !strings.Contains(got[0].Err.Error(), node+"-wal") {
					t.Errorf("%+v (%v), want it refused for the log", got[0], got[0].Reason)
				}
				if read(t, live) != read(t, old) || read(t, live+"-wal") != log {
					t.Fatal("the refused files changed")
				}
			}
			if err := os.Remove(live + "-wal"); err != nil {
				t.Fatal(err)
			}
			had := readStore(t, old).event
			if _, got := mustBegin(t, dir, one); got[0].Reason != PutBack || readStore(t, live).event != had+raised {
				t.Errorf("without the log: %+v (%v), event number %d", got[0], got[0].Reason, readStore(t, live).event)
			}
		})
	}
}

// A marker that cannot be written, however often the process starts, leaves a store the
// next one knows.
func TestAMarkerThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), newer)
	mustBegin(t, dir, one)
	want := readStore(t, filepath.Join(dir, node)).event
	endProcess(t, dir)
	marker := filepath.Join(dir, Marker)
	for range 3 {
		var giveBack func()
		_, got, err := begin(t.Context(), dir, one, func(step string) bool {
			if step == "mark" {
				giveBack = asFolder(t, marker)
			}
			return false
		})
		giveBack()
		if err != nil || got[0].Reason != Running {
			t.Fatalf("%+v, %v", got, err)
		}
	}
	if _, got := mustBegin(t, dir, one); got[0].Reason != Running || readStore(t, filepath.Join(dir, node)).event != want {
		t.Errorf("%+v (%v), want the store of the last run", got[0], got[0].Reason)
	}
}

// Another program that has the database open keeps the names in the log. The store is known
// all the same, and a copy by what is read with the log.
func TestAStoreAnotherProgramHasOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live := filepath.Join(dir, node)
	writeStore(t, live, newer)
	other, err := sql.Open("sqlite", live)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	var n int
	if err := other.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM matter_settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	mustBegin(t, dir, one)
	want := readStore(t, live).event
	for i := range 4 {
		if i == 3 {
			if err := other.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if _, got := mustBegin(t, dir, one); got[0].Reason != Running || readStore(t, live).event != want {
			t.Errorf("start %d: %+v (%v), want the store of the last run", i, got[0], got[0].Reason)
		}
	}
}

// What store.Restore put into a directory is taken for restored once, also where the
// marker did not list the store.
func TestARestoredFileIsTakenForOneOnce(t *testing.T) {
	t.Parallel()
	from, dir := filepath.Join(t.TempDir(), "s.db"), t.TempDir()
	live := filepath.Join(dir, node)
	writeStore(t, live, newer)
	d, _ := mustBegin(t, dir, one)
	if err := d.Closed(node)(t.Context(), from); err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	live = filepath.Join(dir, node)
	if err := store.Restore(t.Context(), from, live); err != nil {
		t.Fatal(err)
	}
	old := copyOf(t, live)
	for range 3 {
		mustBegin(t, dir, one)
		goOn(t, live)
	}
	putInPlace(t, dir, node, old)
	if _, got := mustBegin(t, dir, one); got[0].Reason != PutBack {
		t.Errorf("%+v (%v), want it raised", got[0], got[0].Reason)
	}
}

// A start that goes on with a restore that was cut short announces nothing anew, which
// would need room on the disk, and a restore sets the live store aside with its log.
func TestARestoreCutBeforeTheNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live := filepath.Join(dir, node)
	writeStore(t, live, older)
	d, _ := mustBegin(t, dir, one)
	take(t, d, node)
	db := openStore(t, live)
	if err := store.New(db).SetSetting(t.Context(), valueKey, "in the log"); err != nil {
		t.Fatal(err)
	}
	log, file := read(t, live+"-wal"), read(t, live)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, live, file)
	dir = archive(t, dir)
	live = filepath.Join(dir, node)
	write(t, live+"-wal", log)
	if _, _, err := begin(t.Context(), dir, one, func(s string) bool { return s == "mark the start of "+node }); !errors.Is(err, errInterrupted) {
		t.Fatalf("Begin = %v, want it cut", err)
	}
	endProcess(t, dir)
	var said []string
	_, got, err := begin(t.Context(), dir, one, func(s string) bool { said = append(said, s); return false })
	if err != nil || got[0].Reason != Restored || slices.Contains(said, "name the decision") {
		t.Errorf("%+v, %v after %q, want it to go on with the decision", got, err, said)
	}
	aside := filepath.Join(dir, SetAside, node, node)
	if !isThere(t, aside) || !isThere(t, aside+"-wal") || read(t, aside+"-wal") != log {
		t.Error("the former store is not set aside with its log")
	}
}

// A start that ends after it named the store, in a process that could not write its marker
// before, leaves a store the next one of the process knows.
func TestACutStartAfterAnUnwrittenMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), newer)
	mustBegin(t, dir, one)
	want := readStore(t, filepath.Join(dir, node)).event
	var giveBack func()
	if _, _, err := begin(t.Context(), dir, one, func(step string) bool {
		if step == "mark" {
			giveBack = asFolder(t, filepath.Join(dir, Marker))
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	giveBack()
	if _, _, err := begin(t.Context(), dir, one, func(step string) bool { return step == "mark" }); !errors.Is(err, errInterrupted) {
		t.Fatalf("Begin = %v, want it cut", err)
	}
	if _, got := beginBeside(t, dir, one); got[0].Reason != Running || readStore(t, filepath.Join(dir, node)).event != want {
		t.Errorf("%+v (%v), want the store of the last run", got[0], got[0].Reason)
	}
}
