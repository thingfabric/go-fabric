// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// A store that was sealed after a backup copied it in clear leaves no such copy to a later
// snapshot, whether the live store can be read by then or not.
func TestNoCopyInClearIsCarriedOver(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clearStore(t, filepath.Join(dir, node))
	writeStore(t, filepath.Join(dir, second), older)
	d, _ := mustBegin(t, dir, Set{Stores: three.Stores[:2]})
	take(t, d, node, second)
	sealed(t, filepath.Join(dir, node))
	opened(t, d, node)
	tear(t, filepath.Join(dir, node))
	missed := missedBy(t, d, closedOf(d, node, second), nil)
	if len(missed) != 1 || missed[0].Name != node || !missed[0].Dropped || !missed[0].Kept.IsZero() {
		t.Errorf("missed %+v, want the copy in clear given up", missed)
	}
	if got := holding(t, dir, clearSecret); len(got) != 0 {
		t.Errorf("the secret is in %v", got)
	}
}

// A store that is sealed while a backup runs is missed: its copy is in clear.
func TestAStoreSealedWhileTakingIsMissed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clearStore(t, filepath.Join(dir, node))
	writeStore(t, filepath.Join(dir, second), older)
	d, _ := mustBegin(t, dir, Set{Stores: three.Stores[:2]})
	stores := closedOf(d, node, second)
	stores[second] = func(ctx context.Context, path string) error { // after the one of node
		sealed(t, filepath.Join(dir, node))
		opened(t, d, node)
		return d.Closed(second)(ctx, path)
	}
	if missed := missedBy(t, d, stores, nil); len(missed) != 1 || missed[0].Name != node {
		t.Errorf("missed %+v, want the store that was sealed", missed)
	}
	if got := holding(t, dir, clearSecret); len(got) != 0 {
		t.Errorf("the secret is in %v", got)
	}
}

// A copy that cannot be read now may be the last good one: the Take fails, and the
// snapshot that lies there stays.
func TestAnUnreadableCopyIsNotGivenUp(t *testing.T) {
	t.Parallel()
	if os.Getuid() <= 0 {
		t.Skip("the permissions of a file do not hold for this user")
	}
	for _, name := range []string{node, manifestName} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, d := threeStores(t)
			take(t, d, node, second, third)
			tear(t, filepath.Join(dir, node))
			before := tree(t, dir)
			if err := os.Chmod(filepath.Join(dir, Dir, name), 0); err != nil {
				t.Fatal(err)
			}
			err := d.Take(t.Context(), closedOf(d, node, second, third), nil)
			var incomplete *IncompleteError
			if !errors.Is(err, os.ErrPermission) || errors.As(err, &incomplete) {
				t.Errorf("Take = %v, want it to fail for the copy", err)
			}
			if err := os.Chmod(filepath.Join(dir, Dir, name), 0o600); err != nil {
				t.Fatal(err)
			}
			sameTree(t, "the failed take", tree(t, dir), before)
			if missed := missedBy(t, d, closedOf(d, node, second, third), nil); missed[0].Kept.IsZero() {
				t.Errorf("missed %+v, want the copy kept", missed)
			}
		})
	}
}

// The damaged file of a sealed store is set aside and stays there for the run of the
// process, though nobody can tell whether it holds secrets in clear: the decision says so.
// The next process drops it.
func TestADamagedFileOfASealedStoreStaysAside(t *testing.T) {
	t.Parallel()
	for _, from := range []string{"former", "snapshot"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			live := filepath.Join(dir, node)
			writeStore(t, live, older)
			sealed(t, live)
			if from == "former" {
				write(t, live+".snapshot", read(t, live))
			} else {
				d, _ := mustBegin(t, dir, one)
				take(t, d, node)
			}
			tear(t, live)
			damaged := read(t, live)
			aside := filepath.Join(dir, SetAside, node, node)
			d, got := mustBegin(t, dir, one)
			if !got[0].SetAside || !got[0].AsideInClear || len(got[0].Dropped) != 0 || got[0].DropErr != nil {
				t.Errorf("decision %+v, want the damaged file kept and told", got[0])
			}
			opened(t, d, node)
			if _, again := beginBeside(t, dir, one); !again[0].AsideInClear {
				t.Errorf("one more start of the process: %+v", again[0])
			}
			if !isThere(t, aside) || read(t, aside) != damaged {
				t.Fatal("the damaged file is gone")
			}
			if _, got = mustBegin(t, dir, one); got[0].AsideInClear || !slices.Equal(got[0].Dropped, []string{filepath.Join(SetAside, node, node)}) {
				t.Errorf("the next process: %+v, want the file dropped", got[0])
			}
		})
	}
}

// One more start of the process, for another role, and what its Directory is asked leave
// the backup that stands or runs alone.
func TestAStartBesideABackup(t *testing.T) {
	t.Parallel()
	other := Set{Stores: []Store{{Name: third}}}
	t.Run("one that stands", func(t *testing.T) {
		t.Parallel()
		dir, d := threeStores(t)
		write(t, filepath.Join(dir, settings), "1")
		take(t, d, node, second, third, settings)
		before := tree(t, filepath.Join(dir, Dir))
		b, _ := beginBeside(t, dir, other)
		opened(t, b, third)
		opened(t, d, node)
		sameTree(t, "the snapshot of the running backup", tree(t, filepath.Join(dir, Dir)), before)
		if err := b.Remove(); err != nil || isThere(t, filepath.Join(dir, Dir)) {
			t.Errorf("Remove of the other Directory = %v, and the snapshot is there", err)
		}
	})
	t.Run("one that is made", func(t *testing.T) {
		t.Parallel()
		dir, d := threeStores(t)
		take(t, d, node, second, third)
		stores := closedOf(d, node, third)
		stores[second] = func(ctx context.Context, path string) error {
			b, _ := beginBeside(t, dir, other)
			if err := b.Take(ctx, nil, nil); !errors.Is(err, ErrTaking) {
				t.Errorf("a second Take = %v, want ErrTaking", err)
			}
			return d.Closed(second)(ctx, path)
		}
		if err := d.Take(t.Context(), stores, nil); err != nil {
			t.Error(err)
		}
	})
	t.Run("by another path", func(t *testing.T) {
		t.Parallel()
		dir, d := threeStores(t)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Skip(err)
		}
		b, _ := beginBeside(t, link, other)
		if b.state != d.state {
			t.Error("two paths of one directory are two directories")
		}
	})
	t.Run("at once", func(t *testing.T) {
		t.Parallel()
		dir, d := threeStores(t)
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 4 {
				if err := d.Take(t.Context(), closedOf(d, node, second), nil); err != nil && !errors.Is(err, ErrLeftOut) {
					t.Error(err)
				}
			}
		})
		for range 4 {
			b, _, err := Begin(t.Context(), dir, other)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.Opened(t.Context(), third); err != nil {
				t.Error(err)
			}
		}
		wg.Wait()
		if s, err := readSnapshot(dir); err != nil || s == nil || s.verify(t.Context(), nil) != nil || s.mismatch() != nil {
			t.Errorf("the snapshot: %+v, %v", s, err)
		}
	})
}

// A directory that was replaced under the process is a new one.
func TestADirectoryReplacedUnderTheProcess(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	replace := func() {
		if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
			t.Fatal(err)
		}
	}
	stores := closedOf(d, node)
	stores[node] = func(ctx context.Context, path string) error {
		replace()
		beginBeside(t, dir, three)
		return d.Closed(node)(ctx, path)
	}
	if err := d.Take(t.Context(), stores, nil); !errors.Is(err, ErrNotBegun) {
		t.Errorf("Take = %v, want ErrNotBegun", err)
	}
	if isThere(t, filepath.Join(dir, Dir)) {
		t.Error("there is a snapshot of the stores from before")
	}
	replace()
	writeStore(t, filepath.Join(dir, "later.db"), older) // with the directory that came
	d, got := beginBeside(t, dir, three)
	if got[0].Reason != AtRest {
		t.Errorf("%+v, want the stores taken over anew", got[0])
	}
	opened(t, d, "later.db")
	if _, got = mustBegin(t, dir, Set{Stores: []Store{{Name: "later.db"}}}); got[0].Reason != AtRest {
		t.Errorf("%+v, want it taken over as one that came with the directory", got[0])
	}
}

// A host's row that breaks a CHECK of its table does not make the store a damaged one.
func TestABrokenCheckIsNoDamage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	live := filepath.Join(dir, node)
	writeStore(t, live, newer)
	db := openStore(t, live)
	for _, q := range []string{`CREATE TABLE host_x (v INTEGER CHECK (v > 0))`, `PRAGMA ignore_check_constraints = 1`, `INSERT INTO host_x VALUES (-1)`} {
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	writeStore(t, live+".snapshot", older)
	d, got := mustBegin(t, dir, one)
	if got[0].Source != Live {
		t.Errorf("%+v, want the live store", got[0])
	}
	take(t, d, node)
}

// An empty log beside a former snapshot says nothing.
func TestAnEmptyLogBesideAFormerSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node+".snapshot"), older)
	dropStore(t, dir, node+".snapshot", "-wal", "-shm")
	write(t, filepath.Join(dir, node+".snapshot-wal"), "")
	if _, got := mustBegin(t, dir, one); got[0].Reason != RestoredFormer {
		t.Errorf("%+v, want the former snapshot", got[0])
	}
}

// A Forget that was cut short is ended by the next start, before it could restore what was
// given up.
func TestAForgetCutShort(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	take(t, d, node, second, third)
	for _, sub := range []string{BeforeMigration, SetAside} {
		if err := os.MkdirAll(filepath.Join(dir, sub, second), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, sub, second, second), older.value)
	}
	dropStore(t, dir, second)
	d.steps = func(step string) bool { return step == "remove the copies of "+second }
	if err := d.Forget(second); !errors.Is(err, errInterrupted) {
		t.Fatalf("Forget = %v, want it cut", err)
	}
	if _, got := mustBegin(t, dir, three); got[1].Reason != New {
		t.Errorf("%+v, want nothing of the store", got[1])
	}
	for _, sub := range []string{BeforeMigration, SetAside, Dir} {
		if isThere(t, filepath.Join(dir, sub, second)) {
			t.Errorf("%s has a copy of the store", sub)
		}
	}
	if m, _, err := readMark(filepath.Join(dir, Marker)); err != nil || len(m.Forgetting) != 0 {
		t.Errorf("the marker: %+v, %v", m, err)
	}
}

// A Snapshotter that panics ends its Take.
func TestASnapshotterThatPanics(t *testing.T) {
	t.Parallel()
	dir, d := threeStores(t)
	take(t, d, node, second, third)
	before := tree(t, dir)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		_ = d.Take(t.Context(), map[string]Snapshotter{node: func(context.Context, string) error { panic("x") }}, nil)
	}()
	sameTree(t, "a take that panicked", tree(t, dir), before)
	take(t, d, node, second, third)
}
