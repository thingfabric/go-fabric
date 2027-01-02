// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/store"
)

// rising are the numbers of a store that must not go back.
type rising struct {
	event, checkIn, group, rotating, endpoint, root, bridged uint64
}

func openNumbers(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func setRising(t *testing.T, db *sql.DB, n rising) {
	t.Helper()
	ctx := t.Context()
	if err := store.Apply(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := store.New(db)
	for key, v := range map[string]uint64{
		store.MetadataKeyEventNumber: n.event, groups.GroupDataCounterKey: n.group, "rotating_device_id_lifetime_counter": n.rotating,
	} {
		if err := st.SetMetadataCounter(ctx, key, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveICDCounter(ctx, uint32(n.checkIn)); err != nil { //nolint:gosec // the test's own number
		t.Fatal(err)
	}
	if err := st.SetSettings(ctx, map[store.SettingKey]string{
		store.Setting("basic_information.configuration_version"): strconv.FormatUint(n.root, 10),
		store.Setting("bridged_configuration_version.door"):      strconv.FormatUint(n.bridged, 10),
		store.Setting("bridged.probe"):                           "kept",
		store.Setting("nonvolatile.door.0101.timed"):             "30s",
		store.Setting("nonvolatile.door.0006.4003"):              "1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE matter_endpoint_allocation SET next_endpoint_id = ?", n.endpoint); err != nil {
		t.Fatal(err)
	}
}

func risingOf(t *testing.T, path string) (n rising) {
	t.Helper()
	ctx := t.Context()
	db := openNumbers(t, path)
	defer func() { _ = db.Close() }()
	st := store.New(db)
	metadata := func(key string) uint64 {
		v, _, err := st.GetMetadataCounter(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	setting := func(key store.Setting) uint64 {
		v, _, err := st.GetSetting(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		u, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	checkIn, _, err := st.LoadICDCounter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n = rising{
		event: metadata(store.MetadataKeyEventNumber), checkIn: uint64(checkIn), group: metadata(groups.GroupDataCounterKey),
		rotating: metadata("rotating_device_id_lifetime_counter"),
		root:     setting("basic_information.configuration_version"), bridged: setting("bridged_configuration_version.door"),
	}
	if err := db.QueryRowContext(ctx, "SELECT next_endpoint_id FROM matter_endpoint_allocation").Scan(&n.endpoint); err != nil {
		t.Fatal(err)
	}
	if v, _, err := st.GetSetting(ctx, store.Setting("bridged.probe")); err != nil || v != "kept" {
		t.Errorf("another setting: %q, %v", v, err)
	}
	if v, _, err := st.GetSetting(ctx, store.Setting("nonvolatile.door.0006.4003")); err != nil || v != "1" {
		t.Errorf("a nonvolatile attribute: %q, %v", v, err)
	}
	return n
}

// TestRestoreRaisesWhatMustNotGoBack: a restored store uses no number again that
// the store it replaces has used, whether that one can still be read, was killed
// with its last writes in the log, is damaged, or is gone.
func TestRestoreRaisesWhatMustNotGoBack(t *testing.T) {
	t.Parallel()
	snapshot := rising{event: 65536, checkIn: 5000, group: 7000, rotating: 3, endpoint: 5, root: 2, bridged: 4}
	later := rising{event: 1 << 40, checkIn: 1 << 30, group: 1 << 29, rotating: 9, endpoint: 1200, root: 70, bridged: 8}
	step := rising{event: 1 << 32, checkIn: 1 << 20, group: 1 << 20, rotating: 1000, endpoint: 1000, root: 1000, bridged: 1000}
	plus := func(a, b rising) rising {
		return rising{a.event + b.event, a.checkIn + b.checkIn, a.group + b.group, a.rotating + b.rotating, a.endpoint + b.endpoint, a.root + b.root, a.bridged + b.bridged}
	}
	for name, tc := range map[string]struct {
		former func(t *testing.T, path string, db *sql.DB)
		want   rising
	}{
		"closed": {want: plus(later, step), former: func(t *testing.T, _ string, db *sql.DB) {
			t.Helper()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}},
		"killed": {want: plus(later, step), former: func(t *testing.T, path string, db *sql.DB) {
			t.Helper()
			files := map[string][]byte{}
			for _, suffix := range []string{"", "-wal"} {
				b, err := os.ReadFile(path + suffix)
				if err != nil {
					t.Fatal(err)
				}
				files[suffix] = b
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for suffix, b := range maps.All(files) {
				if err := os.WriteFile(path+suffix, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}},
		"damaged": {want: plus(snapshot, step), former: func(t *testing.T, path string, db *sql.DB) {
			t.Helper()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("no database"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		"gone": {want: plus(snapshot, step), former: func(t *testing.T, path string, db *sql.DB) {
			t.Helper()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path, copied := filepath.Join(dir, "node.db"), filepath.Join(dir, "node.snapshot")
			db := openNumbers(t, path)
			setRising(t, db, snapshot)
			if err := store.Snapshot(t.Context(), db, copied); err != nil {
				t.Fatal(err)
			}
			setRising(t, db, later)
			tc.former(t, path, db)
			if err := store.Restore(t.Context(), copied, path); err != nil {
				t.Fatal(err)
			}
			if got := risingOf(t, path); got != tc.want {
				t.Errorf("restored\n %+v, want\n %+v", got, tc.want)
			}
			left, err := filepath.Glob(path + ".*-*")
			if err != nil || len(left) != 0 {
				t.Errorf("files left behind: %v (%v)", left, err)
			}
		})
	}
}

// TestRestoreNearTheEndOfARange: the 32-bit counters start over past their end, as
// they do in use, never at 0, and the later of two is the one ahead on the ring;
// the next endpoint number stops at the end of its range.
func TestRestoreNearTheEndOfARange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, copied := filepath.Join(dir, "node.db"), filepath.Join(dir, "node.snapshot")
	db := openNumbers(t, path)
	n := rising{event: 1 << 62, checkIn: 1<<32 - 10, group: 1<<32 - 1<<20, rotating: 1, endpoint: 65000, root: 1, bridged: 1}
	setRising(t, db, n)
	if err := store.Snapshot(t.Context(), db, copied); err != nil {
		t.Fatal(err)
	}
	later := n
	later.checkIn = 7
	setRising(t, db, later)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(t.Context(), copied, path); err != nil {
		t.Fatal(err)
	}
	want := rising{event: 1 << 62, checkIn: 7 + 1<<20, group: 1, rotating: 1001, endpoint: 65535, root: 1001, bridged: 1001}
	if got := risingOf(t, path); got != want {
		t.Errorf("restored\n %+v, want\n %+v", got, want)
	}
}

// TestRestoreOfALongRunWithoutAFormerStore: with nothing left to compare with, the
// step is taken from the snapshot's own number, in the upper half of a 32-bit
// counter too: a number ahead by more than half the range is behind for its readers.
func TestRestoreOfALongRunWithoutAFormerStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, copied := filepath.Join(dir, "node.db"), filepath.Join(dir, "node.snapshot")
	db := openNumbers(t, path)
	setRising(t, db, rising{event: 1, checkIn: 1<<31 + 5, group: 3 << 30, rotating: 1, endpoint: 5, root: 1, bridged: 1})
	if err := errors.Join(store.Snapshot(t.Context(), db, copied), db.Close()); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(dir, "other.db")
	if err := store.Restore(t.Context(), copied, restored); err != nil {
		t.Fatal(err)
	}
	if got := risingOf(t, restored); got.checkIn != 1<<31+5+1<<20 || got.group != 3<<30+1<<20 {
		t.Errorf("Check-In counter %d, group counter %d, want the snapshot's and the step", got.checkIn, got.group)
	}
}

// TestRestoreRefusesASnapshotOfABegunReset: a copy made while a factory reset was
// under way would be erased by the next node on it, so it takes no store's place.
func TestRestoreRefusesASnapshotOfABegunReset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, copied := filepath.Join(dir, "node.db"), filepath.Join(dir, "node.snapshot")
	n := rising{event: 1, checkIn: 2, group: 3, rotating: 4, endpoint: 5, root: 6, bridged: 7}
	db := openNumbers(t, path)
	setRising(t, db, n)
	st := store.New(db)
	if err := errors.Join(
		st.SetSetting(t.Context(), store.SettingFactoryResetPending, "1"),
		store.Snapshot(t.Context(), db, copied),
		st.DeleteSettings(t.Context(), store.SettingFactoryResetPending), db.Close(),
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(t.Context(), copied, path); !errors.Is(err, store.ErrSnapshotResetPending) {
		t.Errorf("Restore = %v, want ErrSnapshotResetPending", err)
	}
	if got := risingOf(t, path); got != n {
		t.Errorf("the store moved to %+v", got)
	}
}

// TestRestoreKeepsTheSessions: what commands allowed is the database's that is
// replaced, of each device it knows, a session it no longer has among it. Of a device
// it does not know, and when it cannot be read, it is the snapshot's.
func TestRestoreKeepsTheSessions(t *testing.T) {
	t.Parallel()
	const charger, heater, gone = "nonvolatile.charger.0099.session", "nonvolatile.heater.0098.session", "nonvolatile.gone.0098.session"
	const mode, fresh = "nonvolatile.gone.0006.0000", "nonvolatile.gone.2.0098.session"
	write := func(path string, values map[string]string) {
		t.Helper()
		db := openNumbers(t, path)
		setRising(t, db, rising{event: 1, checkIn: 1, group: 1, rotating: 1, endpoint: 5, root: 1, bridged: 1})
		for k, v := range values {
			if err := store.New(db).SetSetting(t.Context(), store.Setting(k), v); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		former func(path string)
		want   map[string]string
	}{
		"replaced":  {func(path string) { write(path, map[string]string{charger: "now", heater: "paused", mode: "true"}) }, map[string]string{charger: "now", heater: "paused", fresh: "then"}},
		"made anew": {func(path string) { write(path, nil) }, map[string]string{charger: "then", gone: "then", fresh: "then"}},
		"no file":   {func(string) {}, map[string]string{charger: "then", gone: "then", fresh: "then"}},
		"damaged": {func(path string) {
			if err := os.WriteFile(path, []byte("no database, but long enough to be read as one"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, map[string]string{charger: "then", gone: "then", fresh: "then"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			snapshot, path := filepath.Join(dir, "snapshot.db"), filepath.Join(dir, "node.db")
			write(snapshot, map[string]string{charger: "then", gone: "then", fresh: "then"})
			c.former(path)
			if err := store.Restore(t.Context(), snapshot, path); err != nil {
				t.Fatal(err)
			}
			db := openNumbers(t, path)
			defer func() { _ = db.Close() }()
			for _, k := range []string{charger, heater, gone, fresh} {
				v, _, err := store.New(db).GetSetting(t.Context(), store.Setting(k))
				if err != nil || v != c.want[k] {
					t.Errorf("%s is %q, want %q (%v)", k, v, c.want[k], err)
				}
			}
		})
	}
}

// TestRestoreDropsTheTimedStates: the snapshot's commands no longer say what the
// devices do.
func TestRestoreDropsTheTimedStates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	snapshot, path := filepath.Join(dir, "snapshot.db"), filepath.Join(dir, "node.db")
	db := openNumbers(t, snapshot)
	setRising(t, db, rising{event: 1, checkIn: 1, group: 1, rotating: 1, endpoint: 5, root: 1, bridged: 1})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(t.Context(), snapshot, path); err != nil {
		t.Fatal(err)
	}
	db = openNumbers(t, path)
	defer func() { _ = db.Close() }()
	if v, found, err := store.New(db).GetSetting(t.Context(), store.Setting("nonvolatile.door.0101.timed")); err != nil || found {
		t.Errorf("the relock of the snapshot's moment: %q, %v", v, err)
	}
}
