// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/smalldisk"
	"thingfabric.dev/go-fabric/store"
)

// setNext gives the store at file the next endpoint number n and the group counter 5.
func setNext(t *testing.T, file string, n int) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if err := sqlitestore.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO matter_endpoint_allocation (id, next_endpoint_id) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET next_endpoint_id = excluded.next_endpoint_id`, n); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	if err := st.SetMetadataCounter(t.Context(), groups.GroupDataCounterKey, 5); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(t.Context(), store.Setting("basic_information.configuration_version"), "3"); err != nil {
		t.Fatal(err)
	}
}

type numbers struct {
	endpoint, group, configuration int
	restored                       bool // store.SettingRestored is drawn
}

func numbersOf(t *testing.T, file string) (n numbers) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT next_endpoint_id FROM matter_endpoint_allocation`).Scan(&n.endpoint); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	group, _, err := st.GetMetadataCounter(t.Context(), groups.GroupDataCounterKey)
	if err != nil {
		t.Fatal(err)
	}
	version, _, err := st.GetSetting(t.Context(), store.Setting("basic_information.configuration_version"))
	if err != nil {
		t.Fatal(err)
	}
	n.group = int(group)
	n.configuration, _ = strconv.Atoi(version)
	if _, n.restored, err = st.GetSetting(t.Context(), store.SettingRestored); err != nil {
		t.Fatal(err)
	}
	return n
}

// The archive of a daemon at rest may be older than what the daemon did since: no number
// a peer remembers goes back with it, and an ordinary start adds nothing.
func TestAnArchiveAtRestDoesNotBringNumbersBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	writeStore(t, file, older)
	setNext(t, file, 10)
	d, _ := mustBegin(t, dir, one)
	opened(t, d, node)
	restored := archive(t, dir)
	began := numbersOf(t, file)

	for range 2 {
		if _, got := mustBegin(t, restored, one); got[0].NumbersErr != nil {
			t.Fatal(got[0].NumbersErr)
		}
		got := numbersOf(t, filepath.Join(restored, node))
		want := numbers{endpoint: began.endpoint + 1000, group: began.group + 1<<20, configuration: began.configuration + 1000, restored: true}
		if got != want {
			t.Errorf("the numbers are %+v, want %+v", got, want)
		}
		if c := readStore(t, filepath.Join(restored, node)); c.event != older.event+2*raised {
			t.Errorf("the event number is %d, want %d", c.event, older.event+2*raised)
		}
	}
}

// A decision that never gets through raises the numbers once, however often it is tried.
func TestAStartThatFailsAgainAndAgainRaisesOnce(t *testing.T) {
	t.Parallel()
	set := Set{Stores: []Store{{Name: node}, {Name: "rest.db"}}, Files: []File{{Name: "settings.json"}}}
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	writeStore(t, file, older)
	setNext(t, file, 10)
	write(t, filepath.Join(dir, "settings.json"), "{}")
	d, _ := mustBegin(t, dir, set)
	take(t, d, node, "settings.json")
	writeStore(t, filepath.Join(dir, "rest.db"), older) // made between the snapshot and the copy
	dir = archive(t, dir)
	file = filepath.Join(dir, node)
	// Nothing can take the place of a folder that is not empty.
	_ = os.Remove(filepath.Join(dir, "settings.json"))
	if err := os.MkdirAll(filepath.Join(dir, "settings.json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	var first numbers
	for i := range 5 {
		if _, _, err := Begin(t.Context(), dir, set); err == nil {
			t.Fatal("Begin got through")
		}
		if got := numbersOf(t, file); i == 0 {
			first = got
		} else if got != first {
			t.Fatalf("start %d: the numbers are %+v, and were %+v after the first", i+1, got, first)
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if _, got := mustBegin(t, dir, set); got[0].Reason != Restored || got[1].Reason != NotInSnapshot || got[2].Reason != Restored {
		t.Errorf("decisions %+v", got)
	}
	if got := numbersOf(t, file); got != first {
		t.Errorf("the numbers are %+v, and were %+v after the first start", got, first)
	}
	if c := readStore(t, filepath.Join(dir, "rest.db")); c.event != older.event+raised {
		t.Errorf("the event number of the store at rest is %d, want %d", c.event, older.event+raised)
	}
}

// A store of a newer release is not written; the start of that release raises its numbers.
func TestTheNumbersOfANewerStoreWait(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	writeStore(t, file, older)
	stamp := func(by int) {
		t.Helper()
		db := openStore(t, file)
		defer func() { _ = db.Close() }()
		if _, err := db.Exec(`UPDATE matter_metadata SET value = value + ? WHERE key = 'store.schema_version'`, by); err != nil {
			t.Fatal(err)
		}
	}
	stamp(1)
	if _, got := mustBegin(t, dir, one); !errors.Is(got[0].NumbersErr, store.ErrSchemaNewer) {
		t.Errorf("NumbersErr = %v, want ErrSchemaNewer", got[0].NumbersErr)
	}
	if c := readStore(t, file); c != older {
		t.Errorf("the store is %+v, want it unchanged", c)
	}
	// It runs as it is, and so does not answer for a raise under a name from before.
	if m, _, err := readMark(filepath.Join(dir, Marker)); err != nil || len(m.Changing) != 0 || len(m.Taken) != 0 {
		t.Errorf("the marker: %+v, %v", m, err)
	}
	stamp(-1)
	mustBegin(t, dir, one)
	if c := readStore(t, file); c.event != older.event+raised {
		t.Errorf("the event number is %d, want %d", c.event, older.event+raised)
	}
}

// A torn store nobody can replace stays refused until a whole one is there, which is then
// taken over as one from an archive.
func TestARefusedStoreIsCheckedAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, node)
	writeStore(t, file, older)
	zeroLastPage(t, file)
	for range 2 {
		if _, got := mustBegin(t, dir, one); got[0].Reason != Refused || got[0].Err == nil {
			t.Fatalf("decision %+v, want it refused", got[0])
		}
	}
	for _, f := range []string{file, file + "-wal", file + "-shm"} {
		_ = os.Remove(f)
	}
	writeStore(t, file, newer)
	for range 2 {
		if _, got := mustBegin(t, dir, one); got[0].Err != nil {
			t.Fatal(got[0].Err)
		}
		if c := readStore(t, file); c.event != newer.event+raised {
			t.Errorf("the event number is %d, want %d", c.event, newer.event+raised)
		}
	}
}

// A reset that was cut short, which the next start of the role ends, leaves no copy with
// the keys it erases, and no new one is made of a store that is to be migrated as well.
func TestABegunResetLeavesNoCopies(t *testing.T) {
	t.Parallel()
	const secret = "RESET-COPY-MARKER-18d2"
	for _, migrates := range []bool{false, true} {
		dir := t.TempDir()
		file := filepath.Join(dir, node)
		writeStore(t, file, content{secret, 1})
		d, _ := mustBegin(t, dir, one)
		take(t, d, node)
		dir = archive(t, dir)
		file = filepath.Join(dir, node)
		mustBegin(t, dir, one) // a snapshot, and the former store set aside
		old := filepath.Join(dir, BeforeMigration, node)
		if err := os.MkdirAll(old, 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(old, "store-v1.db"), secret)
		db := openStore(t, file)
		if err := store.New(db).SetSetting(t.Context(), store.SettingFactoryResetPending, "1"); err != nil {
			t.Fatal(err)
		}
		if migrates {
			if _, err := db.Exec(`UPDATE matter_metadata SET value = 12 WHERE key = 'store.schema_version'`); err != nil {
				t.Fatal(err)
			}
		}
		_ = db.Close()
		if got := holding(t, dir, secret); len(got) < 4 {
			t.Fatalf("the keys are in %v: the test cannot see a copy", got)
		}
		_, got := mustBegin(t, dir, one)
		if got[0].Source != Live || got[0].Err != nil || got[0].Copy != "" {
			t.Errorf("decision %+v", got[0])
		}
		if got := holding(t, dir, secret); len(got) != 1 || got[0] != node {
			t.Errorf("the keys are in %v, want the store alone, which the role erases", got)
		}
	}
}

// Forget in a callback of the role a Take waits for does not wait for the Take, which
// fails and leaves no copy.
func TestForgetDoesNotWaitForATake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeStore(t, filepath.Join(dir, node), older)
	d, _ := mustBegin(t, dir, one)
	began, reset := make(chan struct{}), make(chan struct{})
	taken := make(chan error, 1)
	go func() {
		err := d.Take(t.Context(), map[string]Snapshotter{node: func(ctx context.Context, path string) error {
			close(began)
			<-reset // the node's snapshot waits for its reset
			return d.Closed(node)(ctx, path)
		}}, nil)
		taken <- err
	}()
	<-began
	if err := d.Take(t.Context(), nil, nil); !errors.Is(err, ErrTaking) {
		t.Errorf("a second Take = %v, want ErrTaking", err)
	}
	if err := d.Forget(node); err != nil {
		t.Error(err)
	}
	close(reset)
	if err := <-taken; err == nil {
		t.Error("the Take made a snapshot with a store that was forgotten meanwhile")
	}
	if isThere(t, filepath.Join(dir, Dir)) || isThere(t, filepath.Join(dir, dirNew)) {
		t.Error("a part of the snapshot is left")
	}
	take(t, d, node)
}

// A plain file that never was does not stand in the way of a backup when the manifest
// that would say so is gone; the last copy of a damaged one does, as long as it is there.
func TestAPlainFileBesideAnUnreadableManifest(t *testing.T) {
	t.Parallel()
	check := func(b []byte) error {
		if string(b) != "{}" {
			return errors.New("damaged")
		}
		return nil
	}
	for _, damaged := range []bool{false, true} {
		set := Set{Stores: []Store{{Name: node}}, Files: []File{{Name: "settings.json", Check: check}}}
		dir := t.TempDir()
		settings := filepath.Join(dir, "settings.json")
		writeStore(t, filepath.Join(dir, node), older)
		if damaged {
			write(t, settings, "{}")
		}
		d, _ := mustBegin(t, dir, set)
		take(t, d, node, "settings.json")
		if damaged {
			write(t, settings, "{")
		}
		if err := os.Remove(filepath.Join(dir, Dir, manifestName)); err != nil {
			t.Fatal(err)
		}
		d, got := mustBegin(t, dir, set)
		opened(t, d, node)
		err := d.Take(t.Context(), map[string]Snapshotter{node: d.Closed(node)}, nil)
		if !damaged && (got[1].Reason != Missing || err != nil) {
			t.Errorf("%v, and Take = %v, want it missing and a snapshot", got[1].Reason, err)
		}
		if damaged && (got[1].Reason != Refused || !errors.Is(err, ErrRefused) || read(t, filepath.Join(dir, Dir, "settings.json")) != "{}") {
			t.Errorf("%v, and Take = %v, want ErrRefused and the last copy in its place", got[1].Reason, err)
		}
	}
}

// The live store behind a symbolic link is decided on with its log.
func TestAStoreBehindALink(t *testing.T) {
	t.Parallel()
	dir, elsewhere := t.TempDir(), t.TempDir()
	target := filepath.Join(elsewhere, "real.db")
	writeStore(t, target, older)
	if err := os.Symlink(target, filepath.Join(dir, node)); err != nil {
		t.Fatal(err)
	}
	d, _ := mustBegin(t, dir, one)
	take(t, d, node)
	if err := os.Remove(filepath.Join(dir, Marker)); err != nil {
		t.Fatal(err)
	}
	if _, got := mustBegin(t, dir, one); got[0].Reason != Restored || !got[0].SetAside {
		t.Errorf("decision %+v", got[0])
	}
	if at, err := os.Readlink(filepath.Join(dir, node)); err != nil || at != target {
		t.Errorf("the link leads to %q, %v", at, err)
	}
	if c := readStore(t, target); c.value != older.value {
		t.Errorf("the store behind the link is %+v", c)
	}
}

// A disk that is full while a snapshot is put in place changes nothing the next start
// needs: with room again it takes the snapshot, and has raised the numbers once.
func TestARestoreOnAFullDisk(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"name the decision", "create the copy"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			disk := smalldisk.New(t)
			file := filepath.Join(disk.Dir, node)
			writeStore(t, file, older)
			d, _ := mustBegin(t, disk.Dir, one)
			take(t, d, node)
			writeStore(t, file, newer)
			if err := os.Remove(filepath.Join(disk.Dir, Marker)); err != nil {
				t.Fatal(err)
			}
			full := false
			for range 3 {
				if _, _, err := begin(t.Context(), disk.Dir, one, func(step string) bool {
					if step == when && !full {
						disk.Fill()
						full = true
					}
					return false
				}); err == nil {
					t.Fatal("the restore got through without room")
				}
			}
			if !full {
				t.Fatalf("no step %q", when)
			}
			if isThere(t, filepath.Join(disk.Dir, Marker)) {
				t.Fatal("the decision counts as through")
			}
			disk.Free()
			if _, got := mustBegin(t, disk.Dir, one); got[0].Reason != Restored || !got[0].SetAside {
				t.Errorf("decision %+v", got[0])
			}
			// One step is that of the directory's first start, the other the restore's.
			if c := readStore(t, file); c.value != older.value || c.event != older.event+2*raised {
				t.Errorf("the store is %+v, want the value of %+v and the event number %d", c, older, older.event+2*raised)
			}
		})
	}
}

// ofANewerRelease stamps the store at file with a schema this release does not know.
func ofANewerRelease(t *testing.T, file string) {
	t.Helper()
	db := openStore(t, file)
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE matter_metadata SET value = value + 1 WHERE key = 'store.schema_version'`); err != nil {
		t.Fatal(err)
	}
}
