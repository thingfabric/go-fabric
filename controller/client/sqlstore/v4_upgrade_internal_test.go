// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// v3Registry is a registry as a release at schema v3 left it, marked by
// the canary under sealer: node "n" with its settings, record, ICD
// registration and onboarding code on endpoint 0 under the v3 cluster ids
// — the code and the ICD keys sealed under the v3 aad, the rest clear, a
// versions row for each — and one attribute of the image.
func v3Registry(t *testing.T, sealer store.Sealer, code, key, pending []byte) *sql.DB {
	t.Helper()
	ctx := t.Context()
	db, err := store.OpenSQLite(t.TempDir()+"/client.db", "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, m := range Migrations()[:3] {
		exec(t, db, m.Up)
	}
	seal := func(cluster datatype.ClusterID, attr datatype.AttributeID, plain []byte) []byte {
		v, err := sealer.Seal(plain, sealAAD("n", 0, cluster, attr))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, r := range []struct {
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		value   []byte
		sealed  bool
	}{
		{v3SettingsCluster, 1, []byte{0x09}, false},
		{v3RecordCluster, 5, []byte{0x05}, false},
		{v3ICDCluster, 0, seal(v3ICDCluster, 0, key), true},
		{v3ICDCluster, 1, seal(v3ICDCluster, 1, pending), true},
		{v3ICDCluster, 2, []byte{0x07}, false},
		{v3OnboardingCluster, 0, seal(v3OnboardingCluster, 0, code), true},
		{v3OnboardingCluster, 1, []byte{0x01}, false},
	} {
		exec(t, db, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 0, ?, ?, ?, ?)`, r.cluster, r.attr, r.value, r.sealed)
		exec(t, db, `INSERT OR IGNORE INTO matter_client_versions(node_id, endpoint, cluster, version) VALUES('n', 0, ?, NULL)`, r.cluster)
	}
	exec(t, db, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value) VALUES('n', 1, 6, 0, x'01')`)
	exec(t, db, `INSERT INTO matter_client_versions(node_id, endpoint, cluster, version) VALUES('n', 1, 6, 5)`)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCanary(ctx, tx, sealer); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestNewSealedMovesTheValuesV3Sealed (issues 36 and 165): a registry a
// v3 release marked and sealed opens after Upgrade under its key. v4's
// SQL moves the clear rows of the node's own entries out of the image
// into their entries and drops their versions rows; the values v3 sealed
// stay where their aad names them until NewSealed, after the canary's key
// check, opens them there and seals them into their entries under the
// entries' aad. NewSealed under another key moves nothing. The image
// keeps its own attribute and version only.
func TestNewSealedMovesTheValuesV3Sealed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	code, key, pending := []byte("MT:V3SEALEDCODE00"), bytes.Repeat([]byte{0xA1}, 16), bytes.Repeat([]byte{0xB2}, 16)
	db := v3Registry(t, internalSealer(t, 1), code, key, pending)
	if err := Upgrade(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	var moved, sealed int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_entries`).Scan(&moved); err != nil || moved != 4 {
		t.Fatalf("entries v4's SQL moved = %d, %v; want the 4 clear fields", moved, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_values WHERE sealed = 1`).Scan(&sealed); err != nil || sealed != 3 {
		t.Fatalf("sealed values left in the image's table = %d, %v; want the 3 v3 sealed", sealed, err)
	}

	if _, err := NewSealed(ctx, db, internalSealer(t, 2)); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("NewSealed under another key = %v, want store.ErrUnseal", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_values WHERE sealed = 1`).Scan(&sealed); err != nil || sealed != 3 {
		t.Errorf("NewSealed under another key moved a value: %d left, %v", sealed, err)
	}

	s, err := NewSealed(ctx, db, internalSealer(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key   store.SettingKey
		field uint32
		want  []byte
	}{
		{codeEntry, 0, code},
		{store.Setting("onboarding"), 1, []byte{0x01}},
		{store.SecretSetting("icd.keys"), 0, key},
		{store.SecretSetting("icd.keys"), 1, pending},
		{store.Setting("icd"), 2, []byte{0x07}},
		{store.Setting("record"), 5, []byte{0x05}},
		{store.Setting("settings"), 1, []byte{0x09}},
	} {
		got, err := s.LoadEntry(ctx, "n", c.key)
		if err != nil || !bytes.Equal(got[c.field], c.want) {
			t.Errorf("entry %s field %d = %x, %v; want %x", c.key.Name(), c.field, got[c.field], err, c.want)
		}
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_entries WHERE sealed = 1`).Scan(&sealed); err != nil || sealed != 3 {
		t.Errorf("sealed entry fields = %d, %v; want 3", sealed, err)
	}
	eps, err := s.Load(ctx, "n")
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 1 || eps[0].Number != 1 || len(eps[0].Clusters) != 1 || eps[0].Clusters[0].ID != 6 ||
		eps[0].Clusters[0].Version == nil || *eps[0].Clusters[0].Version != 5 {
		t.Errorf("the image after the move = %+v; want endpoint 1's OnOff alone", eps)
	}
	if again, err := NewSealed(ctx, db, internalSealer(t, 1)); err != nil {
		t.Errorf("a second NewSealed: %v", err)
	} else if got, _ := again.LoadEntry(ctx, "n", codeEntry); !bytes.Equal(got[0], code) {
		t.Errorf("the code after a second NewSealed reads %q", got[0])
	}
}

// TestV4DownMovesClearEntriesBack: v4's Down puts every clear entry back
// on endpoint 0 under the cluster id v3 kept it under, and leaves v3's
// schema; v4's Up after it moves them out again.
func TestV4DownMovesClearEntriesBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _ := internalDB(t)
	plain := New(db)
	if err := plain.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{
		codeEntry: {0: []byte("MT:CLEAR")}, store.Setting("record"): {5: {0x05}},
	}); err != nil {
		t.Fatal(err)
	}
	exec(t, db, Migrations()[3].Down)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_values WHERE endpoint = 0 AND cluster IN (?, ?)`, v3OnboardingCluster, v3RecordCluster).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows back in the image's table = %d, %v; want 2", n, err)
	}
	exec(t, db, Migrations()[3].Up)
	if got, err := plain.LoadEntry(ctx, "n", codeEntry); err != nil || string(got[0]) != "MT:CLEAR" {
		t.Errorf("the code after Down and Up = %q, %v", got[0], err)
	}
}

// TestUpgradeMovesOnce (issue 36): after v4's move a row of endpoint 0
// under a v3 cluster id is a reported attribute of the image. A later
// Apply, or Migrations' v4 followed by Upgrade, leaves it in the image
// and the node's entries as they were: no attribute a device reports
// becomes an onboarding code, a record or a key.
func TestUpgradeMovesOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	byMigrations, err := store.OpenSQLite(t.TempDir()+"/client.db", "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = byMigrations.Close() })
	for _, m := range Migrations() {
		exec(t, byMigrations, m.Up)
	}
	byApply, _ := internalDB(t)
	for name, db := range map[string]*sql.DB{"Apply": byApply, "Migrations": byMigrations} {
		s := New(db)
		if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{store.Setting("record"): {0: {0x01}}}); err != nil {
			t.Fatal(err)
		}
		for _, c := range []datatype.ClusterID{v3OnboardingCluster, v3RecordCluster} {
			if err := s.Save(ctx, "n", 0, c, map[datatype.AttributeID][]byte{0: []byte("reported")}, nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := Apply(ctx, db, nil); err != nil {
			t.Fatal(err)
		}
		if code, err := s.LoadEntry(ctx, "n", codeEntry); err != nil || len(code) != 0 {
			t.Errorf("%s: the onboarding code after Upgrade = %v, %v; want none", name, code, err)
		}
		if rec, err := s.LoadEntry(ctx, "n", store.Setting("record")); err != nil || !bytes.Equal(rec[0], []byte{0x01}) {
			t.Errorf("%s: the record after Upgrade = %x, %v; want it unchanged", name, rec[0], err)
		}
		eps, err := s.Load(ctx, "n")
		if err != nil || len(eps) != 1 || len(eps[0].Clusters) != 2 {
			t.Errorf("%s: the image after Upgrade = %+v, %v; want both reported clusters", name, eps, err)
		}
	}
}

// TestUpgradeMovesAnOlderReleasesNodes: a node a release before v4 commissioned
// in a registry v4 had moved already becomes one of this release, at every
// open there is one. It gives way to nothing but a commissioning the registry
// holds: that one stays, and so do the rows beside it.
func TestUpgradeMovesAnOlderReleasesNodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _ := internalDB(t)
	s := New(db)
	record := store.Setting("record")
	older := func(node string, cluster datatype.ClusterID, field datatype.AttributeID, value string) {
		t.Helper()
		if err := s.Save(ctx, node, 0, cluster, map[datatype.AttributeID][]byte{field: []byte(value)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(node string, key store.SettingKey, field uint32) string {
		t.Helper()
		e, err := s.LoadEntry(ctx, node, key)
		if err != nil {
			t.Fatal(err)
		}
		return string(e[field])
	}
	// "created" is known here and has no address, "both" has one.
	for node, fields := range map[string]map[uint32][]byte{"created": {4: []byte("new")}, "both": {0: []byte("new")}} {
		if err := s.SaveEntries(ctx, node, map[store.SettingKey]map[uint32][]byte{record: fields}); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range []string{"created", "both", "paired"} {
		older(node, v3RecordCluster, 0, "old address")
		older(node, v3RecordCluster, 4, "old")
		older(node, v3OnboardingCluster, 0, "old code")
		older(node, 0x28, 3, "product")
	}
	older("reported", v3RecordCluster, 4, "no address")
	for range 2 {
		if err := Apply(ctx, db, nil); err != nil {
			t.Fatal(err)
		}
		for _, node := range []string{"created", "paired"} {
			if a, c, code := entry(node, record, 0), entry(node, record, 4), entry(node, codeEntry, 0); a != "old address" || c != "old" || code != "old code" {
				t.Errorf("%s: address %q, field 4 %q, code %q; want the older release's", node, a, c, code)
			}
			if eps, err := s.Load(ctx, node); err != nil || len(eps) != 1 || len(eps[0].Clusters) != 1 {
				t.Errorf("%s: the image is %+v, %v; want what the device reported alone", node, eps, err)
			}
		}
		if a, code := entry("both", record, 0), entry("both", codeEntry, 0); a != "new" || code != "" {
			t.Errorf("both: address %q, code %q; want the newer release's", a, code)
		}
		if a := entry("reported", record, 4); a != "" {
			t.Errorf("a row without a commissioning became the record entry %q", a)
		}
		older("later", v3RecordCluster, 0, "old address")
	}
	if err := Apply(ctx, db, nil); err != nil || entry("later", record, 0) != "old address" {
		t.Errorf("a node the older release paired later is not moved (%v)", err)
	}
}

// dumpTables is every row of every table of db's main schema, as text, so
// two dumps compare a database as a whole.
func dumpTables(t *testing.T, db *sql.DB) string {
	t.Helper()
	ctx := t.Context()
	rows, err := db.QueryContext(ctx, `SELECT name FROM main.sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, table := range tables {
		fmt.Fprintf(&b, "%s:\n", table)
		r, err := db.QueryContext(ctx, `SELECT * FROM main.`+table+` ORDER BY 1, 2, 3`) //nolint:gosec // names from sqlite_master
		if err != nil {
			r, err = db.QueryContext(ctx, `SELECT * FROM main.`+table) //nolint:gosec // names from sqlite_master
			if err != nil {
				t.Fatal(err)
			}
		}
		cols, err := r.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "  %v\n", vals)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

// TestV4DownRefusesSealedEntries: v4's Down over a registry with a sealed
// entry fails at its guard — the entry's aad names its entry, so it would
// not open on the v3 row — and leaves the database as it was.
func TestV4DownRefusesSealedEntries(t *testing.T) {
	t.Parallel()
	db, _ := sealedRegistry(t)
	before := dumpTables(t, db)
	if _, err := db.ExecContext(t.Context(), Migrations()[3].Down); err == nil || !strings.Contains(err.Error(), "v4_down_refuses_sealed_entries") {
		t.Fatalf("v4 Down over a sealed entry = %v, want the guard's CHECK failure", err)
	}
	if after := dumpTables(t, db); after != before {
		t.Errorf("a refused v4 Down changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestNewRefusesToDeleteUnmovedSealedValues: a store without a sealer over
// a registry whose v3 sealed values no NewSealed has moved yet refuses to
// delete one — Save with a nil value, EraseCluster, EraseEndpoint — with
// store.ErrNoSealer, as it refuses to overwrite one, and deletes nothing;
// the image's own rows and EraseNode stay free.
func TestNewRefusesToDeleteUnmovedSealedValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := v3Registry(t, internalSealer(t, 1), []byte("MT:V3SEALEDCODE00"), bytes.Repeat([]byte{0xA1}, 16), bytes.Repeat([]byte{0xB2}, 16))
	if err := Upgrade(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	before := dumpTables(t, db)
	for name, err := range map[string]error{
		"Save nil":      s.Save(ctx, "n", 0, v3OnboardingCluster, map[datatype.AttributeID][]byte{0: nil}, nil),
		"EraseCluster":  s.EraseCluster(ctx, "n", 0, v3ICDCluster),
		"EraseEndpoint": s.EraseEndpoint(ctx, "n", 0),
	} {
		if !errors.Is(err, store.ErrNoSealer) {
			t.Errorf("%s over an unmoved sealed value = %v, want store.ErrNoSealer", name, err)
		}
	}
	if after := dumpTables(t, db); after != before {
		t.Errorf("a refused delete changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if err := s.EraseCluster(ctx, "n", 1, 6); err != nil {
		t.Errorf("EraseCluster of the image's own cluster: %v", err)
	}
	if err := s.EraseNode(ctx, "n"); err != nil {
		t.Errorf("EraseNode: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_values WHERE node_id = 'n'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("values left after EraseNode = %d, %v; want 0", left, err)
	}
}

// TestAnUpgradeTheDatabaseRefusesChangesNothing: the steps due are written together,
// so that one the database does not take leaves the registry as the release before
// wrote it, and the next open that is let does all of them.
func TestAnUpgradeTheDatabaseRefusesChangesNothing(t *testing.T) {
	t.Parallel()
	for name, on := range map[string]string{
		"an entry of the older node":  "INSERT ON matter_client_entries",
		"its row in the image":        "DELETE ON matter_client_values",
		"the version beside that row": "DELETE ON matter_client_versions",
		"the stamp":                   "INSERT ON matter_client_metadata",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, _ := internalDB(t)
			version := datatype.DataVersion(1)
			if err := New(db).Save(ctx, "paired", 0, v3RecordCluster, map[datatype.AttributeID][]byte{0: []byte("address")}, &version); err != nil {
				t.Fatal(err)
			}
			exec(t, db, `DELETE FROM matter_client_metadata WHERE key = '`+metadataKeySchemaVersion+`'`)
			before := dumpTables(t, db)
			exec(t, db, `CREATE TRIGGER refuse BEFORE `+on+` BEGIN SELECT RAISE(ABORT, 'refused'); END`)
			if err := Upgrade(ctx, db, nil); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("Upgrade = %v, want the database's refusal", err)
			}
			if after := dumpTables(t, db); after != before {
				t.Errorf("the registry after the refusal:\n%s\nwant\n%s", after, before)
			}
			exec(t, db, `DROP TRIGGER refuse`)
			if err := Upgrade(ctx, db, nil); err != nil {
				t.Fatal(err)
			}
			if e, err := New(db).LoadEntry(ctx, "paired", store.Setting("record")); err != nil || string(e[0]) != "address" {
				t.Errorf("the node's entry after the upgrade: %q, %v", e[0], err)
			}
		})
	}
}
