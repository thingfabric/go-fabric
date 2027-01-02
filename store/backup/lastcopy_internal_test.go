// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// After a Take that failed, Remove leaves the copy of each store the Take has no good one
// of: its live file may be damaged, and nobody has looked. An archive made then starts from
// the live file where that is whole. The next good copy, or a start that finds the store
// whole, ends it.
func TestAFailedTakeKeepsWhatItDidNotCopy(t *testing.T) {
	t.Parallel()
	failing := errors.New("ended")
	for name, tc := range map[string]struct {
		take func(t *testing.T, dir string, d *Directory) error
		kept []string
	}{
		"missed, and not reached": {take: func(t *testing.T, dir string, d *Directory) error {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			stores := closedOf(d, node, second, third)
			stores[third] = func(ctx context.Context, _ string) error { cancel(); return ctx.Err() }
			return d.Take(ctx, stores, nil)
		}, kept: []string{node, third}},
		"not begun": {take: func(t *testing.T, dir string, d *Directory) error {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			return d.Take(ctx, closedOf(d, node, second, third), nil)
		}, kept: []string{node, second, third}},
		"removed meanwhile": {take: func(t *testing.T, dir string, d *Directory) error {
			t.Helper()
			stores := closedOf(d, node, second)
			stores[third] = func(context.Context, string) error {
				if err := d.Remove(); err != nil {
					t.Error(err)
				}
				return failing
			}
			return d.Take(t.Context(), stores, nil)
		}, kept: []string{node, third}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, d := threeStores(t)
			take(t, d, node, second, third)
			tear(t, filepath.Join(dir, node))
			err := tc.take(t, dir, d)
			if incomplete := (*IncompleteError)(nil); err == nil || errors.As(err, &incomplete) {
				t.Fatalf("Take = %v, want it to fail", err)
			}
			for range 2 {
				if err := d.Remove(); err != nil {
					t.Fatal(err)
				}
			}
			for _, n := range []string{node, second, third} {
				if want := slices.Contains(tc.kept, n); isThere(t, filepath.Join(dir, Dir, n)) != want {
					t.Errorf("the copy of %s is there: %v, want %v", n, !want, want)
				}
			}
			_, got := mustBegin(t, archive(t, dir), three)
			if got[0].Reason != RestoredOlder || got[2].Reason != NotInSnapshot {
				t.Errorf("the archive: %+v, want the older copy for the damaged store alone", got)
			}
			if missed := missedBy(t, d, closedOf(d, node, second, third), nil); len(missed) != 1 || missed[0].Kept.IsZero() {
				t.Errorf("the next Take missed %+v, want the damaged store with its copy", missed)
			}
			if d, got = mustBegin(t, dir, three); got[0].Reason != RestoredOverDamaged {
				t.Errorf("the next start: %+v, want the copy", got[0])
			}
			for _, s := range three.Stores {
				opened(t, d, s.Name)
			}
			if err := d.Remove(); err != nil || isThere(t, filepath.Join(dir, Dir)) {
				t.Errorf("Remove = %v, and the copies are there after each store opened", err)
			}
		})
	}
}

// An older copy nobody can read now is not given up, and does not keep the other stores from
// their backup: it goes along as it is, by a hard link, or moved where the file system has
// none.
func TestAnUnreadableOlderCopyGoesAlong(t *testing.T) {
	t.Parallel()
	unread := func(step string) bool { return strings.HasPrefix(step, "read ") }
	lay := func(t *testing.T) (dir string, d *Directory) {
		t.Helper()
		dir, d = threeStores(t)
		sealed(t, filepath.Join(dir, node))
		opened(t, d, node) // whether the copy holds secrets in clear is to be judged as well
		take(t, d, node, second, third)
		tear(t, filepath.Join(dir, node))
		d.steps = unread
		return dir, d
	}
	noLink := func(step string) bool { return unread(step) || strings.HasPrefix(step, "link ") }
	for name, steps := range map[string]steps{"linked": unread, "moved": noLink} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, d := lay(t)
			d.steps = steps
			for range 2 {
				missed := missedBy(t, d, closedOf(d, node, second, third), nil)
				if len(missed) != 1 || missed[0].Name != node || missed[0].Kept.IsZero() || !errors.Is(missed[0].Err, errInterrupted) {
					t.Fatalf("missed %+v, want the store, its copy kept and why it cannot be read", missed)
				}
				if err := d.Remove(); err != nil {
					t.Fatal(err)
				}
			}
			if _, got := mustBegin(t, dir, three); got[0].Reason != RestoredOverDamaged {
				t.Errorf("%+v, want the copy", got[0])
			}
		})
	}
	t.Run("cut", func(t *testing.T) {
		t.Parallel()
		for _, step := range []string{"move " + node, "name the snapshot", "remove the former snapshot"} {
			dir, d := lay(t)
			d.steps = func(s string) bool { return noLink(s) || s == step }
			if err := d.Take(t.Context(), closedOf(d, node, second, third), nil); !errors.Is(err, errInterrupted) {
				t.Fatalf("Take = %v, want it cut before %s", err, step)
			}
			mustBegin(t, dir, Set{})
			if _, got := mustBegin(t, dir, three); got[0].Reason != RestoredOverDamaged {
				t.Errorf("cut before %s: %+v, want the copy", step, got[0])
			}
		}
	})
	t.Run("neither", func(t *testing.T) {
		t.Parallel()
		dir, d := lay(t)
		tear(t, filepath.Join(dir, second))
		stays := filepath.Join(dir, dirOld, second)
		d.steps = func(s string) bool {
			if s == "move "+second { // after the one of node; a file that is not there stands for one that cannot be moved
				if err := os.Rename(stays, filepath.Join(dir, "away")); err != nil {
					t.Error(err)
				}
			}
			return noLink(s)
		}
		err := d.Take(t.Context(), closedOf(d, node, second, third), nil)
		if incomplete := (*IncompleteError)(nil); err == nil || errors.As(err, &incomplete) {
			t.Errorf("Take = %v, want it to fail", err)
		}
		if s, err := readSnapshot(dir); err != nil || s == nil || s.err != nil || isThere(t, filepath.Join(dir, dirNew)) {
			t.Errorf("the former snapshot: %+v, %v, want it in its place", s, err)
		}
		if !isThere(t, filepath.Join(dir, Dir, node)) {
			t.Error("the copy that was moved is not back")
		}
	})
}

// A start of another process does not take the folder from under a Take, whatever stores it
// names, and neither does a Take of it.
func TestAStartOfAnotherProcessBesideATake(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	at, err := resolvedDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	stores := closedOf(d, node, third)
	stores[second] = func(ctx context.Context, path string) error {
		endProcess(t, dir) // the one that begins now knows nothing of this one
		_, _, err := Begin(ctx, dir, Set{Stores: []Store{{Name: "other.db"}}})
		if !errors.Is(err, store.ErrLocked) {
			t.Errorf("Begin = %v, want ErrLocked", err)
		}
		directories.mu.Lock()
		directories.by[at] = d.state
		directories.mu.Unlock()
		return d.Closed(second)(ctx, path)
	}
	if err := d.Take(t.Context(), stores, nil); err != nil {
		t.Error(err)
	}
	endProcess(t, dir) // the lock went with the Take
	if _, _, err := Begin(t.Context(), dir, Set{Stores: []Store{{Name: "other.db"}}}); err != nil {
		t.Error(err)
	}
}

// What a failed Take has Remove keep is no copy in clear of a store sealed since.
func TestAFailedTakeKeepsNoCopyInClear(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clearStore(t, filepath.Join(dir, node))
	d, _ := mustBegin(t, dir, one)
	take(t, d, node)
	sealed(t, filepath.Join(dir, node))
	opened(t, d, node)
	if got := holding(t, filepath.Join(dir, Dir), clearSecret); len(got) != 1 {
		t.Fatalf("the secret is in %v: the test cannot see a copy", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Take(ctx, closedOf(d, node), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Take = %v", err)
	}
	if err := d.Remove(); err != nil {
		t.Error(err)
	}
	if got := holding(t, dir, clearSecret); len(got) != 0 {
		t.Errorf("the secret is still in %v", got)
	}
}

// What a failed Take has the snapshot keep ends with a start that finds the files good, and
// not with another store that opens.
func TestAStartEndsWhatAFailedTakeKeeps(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := Set{Stores: one.Stores, Files: []File{{Name: settings}}}
	writeStore(t, filepath.Join(dir, node), older)
	write(t, filepath.Join(dir, settings), "{}")
	d, _ := mustBegin(t, dir, set)
	take(t, d, node, settings)
	d, _ = mustBegin(t, dir, set) // the hook after that backup did not run
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Take(ctx, closedOf(d, node), []File{{Name: settings}}); !errors.Is(err, context.Canceled) {
		t.Errorf("Take = %v", err)
	}
	opened(t, d, node)
	if !isThere(t, filepath.Join(dir, Dir, settings)) {
		t.Error("the copy of the file went with the store")
	}
	beginBeside(t, dir, set)
	opened(t, d, node)
	if isThere(t, filepath.Join(dir, Dir)) {
		t.Error("the snapshot stays after a start found each file good")
	}
}
