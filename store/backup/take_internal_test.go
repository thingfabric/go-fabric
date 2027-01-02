// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/smalldisk"
	"thingfabric.dev/go-fabric/store"
)

// handleSnapshot is the Snapshotter of a role that has the store open.
func handleSnapshot(t *testing.T, file string, c content) (snapshot Snapshotter, end func()) {
	t.Helper()
	db := openStore(t, file)
	fill(t, db, c)
	return func(ctx context.Context, path string) error { return store.Snapshot(ctx, db, path) }, func() { _ = db.Close() }
}

// A backup of a serving daemon: the snapshot beside the live store is what the archive
// starts from, with its files the owner's alone.
func TestTakeWhileServing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := Set{Stores: []Store{{Name: node}}, Files: []File{{Name: "settings.json"}}}
	d, _ := mustBegin(t, dir, set)
	write(t, filepath.Join(dir, "settings.json"), "{}")
	snapshot, end := handleSnapshot(t, filepath.Join(dir, node), older)
	defer end()
	if err := d.Take(t.Context(), map[string]Snapshotter{node: snapshot}); err != nil {
		t.Fatal(err)
	}
	if standing, err := Standing(dir); err != nil || !standing {
		t.Errorf("Standing = %v, %v after Take", standing, err)
	}
	if info, err := os.Stat(filepath.Join(dir, Dir)); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Errorf("the folder is %v, %v, want it its owner's alone", info.Mode(), err)
	}
	for _, name := range []string{node, "settings.json", manifestName} {
		if info, err := os.Stat(filepath.Join(dir, Dir, name)); err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v, %v, want it its owner's alone", name, info, err)
		}
	}
	restored := archive(t, dir)
	if err := d.Remove(); err != nil {
		t.Fatal(err)
	}
	if standing, err := Standing(dir); err != nil || standing {
		t.Errorf("Standing = %v, %v after Remove", standing, err)
	}
	if _, got := mustBegin(t, restored, set); got[0].Reason != Restored || got[1].Reason != Restored {
		t.Errorf("the archive starts as %v, %v", got[0].Reason, got[1].Reason)
	}
	if got := readStore(t, filepath.Join(restored, node)); got.value != older.value {
		t.Errorf("the archive has %+v, want %+v", got, older)
	}
}

// A Take that fails leaves no snapshot, its own or that of an earlier backup, which an
// archive made all the same would bring back; and nothing else changes.
func TestATakeThatFailsLeavesNoSnapshot(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	bad := func([]byte) error { return refused }
	for name, tc := range map[string]struct {
		file   File
		stores func(d *Directory) map[string]Snapshotter
		is     error
	}{
		"a snapshotter": {stores: func(d *Directory) map[string]Snapshotter {
			return map[string]Snapshotter{node: d.Closed(node), "x.db": func(context.Context, string) error { return refused }}
		}, is: refused},
		"no store": {stores: func(d *Directory) map[string]Snapshotter {
			return map[string]Snapshotter{node: d.Closed(node), "x.db": d.Closed("x.db")}
		}, is: store.ErrNoStore},
		"a name":         {stores: func(d *Directory) map[string]Snapshotter { return map[string]Snapshotter{"../x": d.Closed(node)} }, is: ErrName},
		"a name, closed": {stores: func(d *Directory) map[string]Snapshotter { return map[string]Snapshotter{node: d.Closed("../x")} }, is: ErrName},
		"a damaged plain file": {file: File{Name: "settings.json", Check: bad}, stores: func(d *Directory) map[string]Snapshotter {
			return map[string]Snapshotter{node: d.Closed(node)}
		}, is: refused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeStore(t, filepath.Join(dir, node), older)
			d, _ := mustBegin(t, dir, one)
			take(t, d, node)
			if tc.file.Name != "" {
				d.files = []File{tc.file}
				write(t, filepath.Join(dir, tc.file.Name), "x")
			}
			before := tree(t, dir)
			if err := d.Take(t.Context(), tc.stores(d)); !errors.Is(err, tc.is) {
				t.Errorf("Take = %v, want %v", err, tc.is)
			}
			if name != "a name" { // which is refused before anything else
				for f := range before {
					if filepath.Dir(f) == Dir {
						delete(before, f)
					}
				}
			}
			sameTree(t, "a failed take", tree(t, dir), before)
		})
	}
}

// A directory that was replaced under the daemon takes no snapshot of its old stores.
func TestTakeNeedsTheMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	if err := d.Take(t.Context(), map[string]Snapshotter{node: d.Closed(node)}); !errors.Is(err, ErrNotBegun) {
		t.Errorf("Take = %v, want ErrNotBegun", err)
	}
}

// The snapshot goes store by store; one that a backup made since is not touched.
func TestOpenedRemovesWhatTheStartFound(t *testing.T) {
	t.Parallel()
	two := Set{Stores: []Store{{Name: node}, {Name: "second.db"}}, Files: []File{{Name: "settings.json"}}}
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	writeStore(t, filepath.Join(dir, "second.db"), older)
	write(t, filepath.Join(dir, "settings.json"), "{}")
	d, _ := mustBegin(t, dir, two)
	take(t, d, node, "second.db")
	restored := archive(t, dir)

	d, _ = mustBegin(t, restored, two)
	opened(t, d, node)
	if isThere(t, filepath.Join(restored, Dir, node)) || isThere(t, filepath.Join(restored, Dir, "settings.json")) {
		t.Error("the snapshot holds what has opened")
	}
	// The second store has not opened yet: a start decides for it as before.
	if s, err := readSnapshot(restored); err != nil || s == nil || s.verify(t.Context(), nil) != nil || s.mismatch() != nil {
		t.Errorf("the rest of the snapshot: %+v, %v", s, err)
	}
	opened(t, d, "second.db")
	if isThere(t, filepath.Join(restored, Dir)) {
		t.Error("the snapshot is there after the last store opened")
	}

	d, _ = mustBegin(t, dir, two) // the snapshot is left over
	take(t, d, node, "second.db") // and a backup begins before the stores were reported
	before := tree(t, filepath.Join(dir, Dir))
	opened(t, d, node)
	opened(t, d, "second.db")
	sameTree(t, "the snapshot of a running backup", tree(t, filepath.Join(dir, Dir)), before)
}

// After Forget no file below the directory holds the store's bytes, and the other
// store's copies are as they were.
func TestForgetLeavesNoCopy(t *testing.T) {
	t.Parallel()
	const secret, other = "FORGET-MARKER-7c11", "KEPT-MARKER-02aa"
	two := Set{Stores: []Store{{Name: node, Former: "old.snapshot"}, {Name: "second.db"}}}
	for _, manifestGone := range []bool{false, true} {
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), content{secret, 1})
		writeStore(t, filepath.Join(dir, "second.db"), content{other, 1})
		d, _ := mustBegin(t, dir, two)
		take(t, d, node, "second.db")
		dir = archive(t, dir)
		d, _ = mustBegin(t, dir, two) // the snapshot and the set-aside stores
		writeStore(t, filepath.Join(dir, "old.snapshot"), content{secret, 1})
		for _, sub := range []string{filepath.Join(BeforeMigration, node), filepath.Join(asideNew, node), filepath.Join(asideNew, asidePart+node), dirNew, dirOld} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, sub, "x.db"), secret)
		}
		if manifestGone {
			_ = os.Remove(filepath.Join(dir, Dir, manifestName))
		}
		if got := holding(t, dir, secret); len(got) < 8 {
			t.Fatalf("the store's bytes are in %v: the test cannot see a copy", got)
		}
		copies := len(holding(t, dir, other))
		if err := d.Forget(node); err != nil {
			t.Fatal(err)
		}
		if got := holding(t, dir, secret); !slices.Equal(got, []string{node}) {
			t.Errorf("after Forget the store's bytes are in %v, want its own file alone", got)
		}
		if got := len(holding(t, dir, other)); got != copies {
			t.Errorf("the other store is in %d files, and was in %d", got, copies)
		}
		if s, err := readSnapshot(dir); !manifestGone && (err != nil || s.verify(t.Context(), nil) != nil || s.mismatch() != nil) {
			t.Errorf("the rest of the snapshot: %v, %v", s, err)
		}
	}
}

// What a backup leaves out, in every state of the directory: the marker, the index, the
// process id, temporary files and the copies for this machine; and nothing that a start
// needs.
func TestExcludes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	snapshotBeside(t, dir)
	dir = archive(t, dir)
	d, _ := mustBegin(t, dir, one)
	snapshot, end := handleSnapshot(t, filepath.Join(dir, node), newer)
	defer end()
	if err := d.Take(t.Context(), map[string]Snapshotter{node: snapshot}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"settings.json", node + "-journal", node + ".restore-pending", node + ".tmp-12", node + ".part-12",
		filepath.Join(dirNew, node), filepath.Join(dirOld, node), filepath.Join(asideNew, node, node), filepath.Join(asideOld, node, node),
		filepath.Join(BeforeMigration, node, "store-v1.db"),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, rel), "x")
	}
	var in, out []string
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			if rel = filepath.ToSlash(rel); leftOut(rel) {
				out = append(out, rel)
			} else {
				in = append(in, rel)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(in)
	slices.Sort(out)
	if want := []string{
		"backup-snapshot/manifest.json", "backup-snapshot/node.db", "node.db", "node.db-journal", "node.db-wal",
		"node.db.restore-pending", "settings.json",
	}; !slices.Equal(in, want) {
		t.Errorf("the archive has %q, want %q", in, want)
	}
	if want := []string{
		"backup-snapshot.new/node.db", "backup-snapshot.old/node.db", "before-migration/node.db/store-v1.db", "node.db-shm", "node.db.lock", "node.db.part-12",
		"node.db.pid", "node.db.tmp-12", "not-in-a-backup", "set-aside.new/node.db/node.db", "set-aside.old/node.db/node.db", "set-aside/node.db/node.db",
	}; !slices.Equal(withoutLogs(out), want) {
		t.Errorf("left out are %q, want %q", withoutLogs(out), want)
	}
}

// withoutLogs drops the log of a store that is set aside, which depends on how it ended.
func withoutLogs(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return filepath.Dir(n) != "." && filepath.Ext(n) != ".db" })
}

const childDir = "GO_FABRIC_BACKUP_CHILD_DIR"

// TestTheWritingChild is the process TestAKilledStoreIsWholeInACopy kills.
func TestTheWritingChild(t *testing.T) {
	dir := os.Getenv(childDir)
	if dir == "" {
		return
	}
	db := openStore(t, filepath.Join(dir, node))
	st := store.New(db)
	for n := 1; ; n++ {
		if err := st.SetSetting(t.Context(), valueKey, strconv.Itoa(n)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "confirmed"), []byte(strconv.Itoa(n)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The archive of a daemon that was killed while it wrote starts with every write that
// was confirmed.
func TestAKilledStoreIsWholeInACopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), content{"0", 7})
	mustBegin(t, dir, one)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestTheWritingChild$", "-test.timeout=2m") //nolint:gosec // this test's own binary
	child.Env = append(os.Environ(), childDir+"="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	confirmed := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "confirmed"))
		n, _ := strconv.Atoi(string(b))
		return n
	}
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for confirmed() < 50 {
		select {
		case <-deadline.C:
			_ = child.Process.Kill()
			t.Fatal("the child wrote nothing within a minute")
		case <-tick.C:
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	last := confirmed()
	if info, err := os.Stat(filepath.Join(dir, node+"-wal")); err != nil || info.Size() == 0 {
		t.Errorf("the killed store has no log: the test does not see one in the copy (%v)", err)
	}
	dir = archive(t, dir)
	if _, got := mustBegin(t, dir, one); got[0].Reason != AtRest {
		t.Errorf("the archive starts as %v, want %v", got[0].Reason, AtRest)
	}
	got := readStore(t, filepath.Join(dir, node))
	if n, _ := strconv.Atoi(got.value); n < last || got.event != 7+2*raised {
		t.Errorf("the store has write %s and event %d, want write %d or the next, and a step for each directory it was new in", got.value, got.event, last)
	}
}

// A full disk does not keep the daemon down: the marker is made up for by the next
// backup.
func TestBeginOnAFullDisk(t *testing.T) {
	t.Parallel()
	disk := smalldisk.New(t)
	writeStore(t, filepath.Join(disk.Dir, node), newer)
	disk.Fill()
	set := Set{Stores: []Store{{Name: node}}}
	d, got, err := Begin(t.Context(), disk.Dir, set)
	if err != nil || got[0].Reason != AtRest {
		t.Fatalf("Begin on a full disk = %+v, %v", got, err)
	}
	if err := d.Take(t.Context(), map[string]Snapshotter{node: d.Closed(node)}); err == nil {
		t.Error("Take on a full disk reported success")
	}
	if got[0].NumbersErr == nil {
		t.Error("the numbers were not raised, and the host was not told")
	}
	disk.Free()
	take(t, d, node)
	if !isThere(t, filepath.Join(disk.Dir, Marker)) {
		t.Error("the marker was not made up for")
	}
	// The next start makes the numbers up for, once.
	for range 2 {
		if _, got = mustBegin(t, disk.Dir, set); got[0].NumbersErr != nil {
			t.Error(got[0].NumbersErr)
		}
		if c := readStore(t, filepath.Join(disk.Dir, node)); c.event != newer.event+raised {
			t.Errorf("the event number is %d, want %d", c.event, newer.event+raised)
		}
	}
}

// The last copy of a store that could not start stays: neither the end of the daemon
// nor a backup of the others removes it.
func TestTheSnapshotOfARefusedStoreStays(t *testing.T) {
	t.Parallel()
	two := Set{Stores: []Store{{Name: node}, {Name: "second.db"}}}
	for _, manifestGone := range []bool{false, true} {
		dir := t.TempDir()
		writeStore(t, filepath.Join(dir, node), older)
		writeStore(t, filepath.Join(dir, "second.db"), older)
		d, _ := mustBegin(t, dir, two)
		take(t, d, node, "second.db")
		kept := filepath.Join(dir, Dir, node)
		tear(t, kept)
		tear(t, filepath.Join(dir, node))
		if manifestGone {
			if err := os.Remove(filepath.Join(dir, Dir, manifestName)); err != nil {
				t.Fatal(err)
			}
		}
		want := read(t, kept)
		d, got := mustBegin(t, dir, two)
		if got[0].Reason != Refused || got[1].Reason != SnapshotLeft {
			t.Fatalf("decisions: %+v", got)
		}
		opened(t, d, "second.db")
		if err := d.Take(t.Context(), map[string]Snapshotter{"second.db": d.Closed("second.db")}); !errors.Is(err, ErrRefused) {
			t.Errorf("Take = %v, want ErrRefused", err)
		}
		if err := d.Remove(); err != nil {
			t.Error(err)
		}
		if !isThere(t, kept) || read(t, kept) != want {
			t.Fatal("the last copy of the refused store is gone")
		}
		if err := d.Forget(node); err != nil {
			t.Fatal(err)
		}
		take(t, d, "second.db")
		if err := d.Remove(); err != nil || isThere(t, filepath.Join(dir, Dir)) {
			t.Errorf("Remove = %v, and the snapshot stays after the store was given up", err)
		}
	}
}
