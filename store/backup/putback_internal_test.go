// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"errors"
	"path/filepath"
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
