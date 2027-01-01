// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// TestEntryCallsRefuse: the entry methods refuse a nil key and one name
// given as both kinds, report a database they cannot reach, and a nil
// field deletes it; EraseEntries drops the named entries of the node only;
// NodeIDs lists a node that holds entries only.
func TestEntryCallsRefuse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _ := internalDB(t)
	s := New(db)
	rec, onb := store.Setting("record"), store.Setting("onboarding")
	if _, err := s.LoadEntry(ctx, "n", nil); !errors.Is(err, errNilEntryKey) {
		t.Errorf("LoadEntry with a nil key = %v", err)
	}
	if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{nil: {0: {1}}}); !errors.Is(err, errNilEntryKey) {
		t.Errorf("SaveEntries with a nil key = %v", err)
	}
	if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{rec: {0: {1}}, store.SecretSetting("record"): {1: {2}}}); !errors.Is(err, store.ErrSettingKind) {
		t.Errorf("SaveEntries with one name as both kinds = %v, want store.ErrSettingKind", err)
	}
	if err := s.EraseEntries(ctx, "n", rec, nil); !errors.Is(err, errNilEntryKey) {
		t.Errorf("EraseEntries with a nil key = %v", err)
	}
	if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{rec: {0: {1}, 1: {2}}, onb: {1: {3}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEntries(ctx, "m", map[store.SettingKey]map[uint32][]byte{rec: {0: {9}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{rec: {1: nil}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LoadEntry(ctx, "n", rec); err != nil || len(got) != 1 || !bytes.Equal(got[0], []byte{1}) {
		t.Errorf("the record after a nil field = %v, %v; want field 0 alone", got, err)
	}
	if ids, err := s.NodeIDs(ctx); err != nil || len(ids) != 2 || ids[0] != "m" || ids[1] != "n" {
		t.Errorf("NodeIDs of nodes with entries only = %v, %v", ids, err)
	}
	if err := s.EraseEntries(ctx, "n", rec); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LoadEntry(ctx, "n", rec); len(got) != 0 {
		t.Errorf("the erased record = %v", got)
	}
	if got, _ := s.LoadEntry(ctx, "n", onb); len(got) != 1 {
		t.Errorf("EraseEntries took the onboarding entry too: %v", got)
	}
	if got, _ := s.LoadEntry(ctx, "m", rec); len(got) != 1 {
		t.Errorf("EraseEntries took another node's record: %v", got)
	}

	closed, _ := internalDB(t)
	_ = closed.Close()
	c := New(closed)
	if _, err := c.LoadEntry(ctx, "n", rec); err == nil {
		t.Error("LoadEntry on a closed database")
	}
	if err := c.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{rec: {0: {1}}}); err == nil {
		t.Error("SaveEntries on a closed database")
	}
	if err := c.EraseEntries(ctx, "n", rec); err == nil {
		t.Error("EraseEntries on a closed database")
	}
	if _, err := c.NodeIDs(ctx); err == nil {
		t.Error("NodeIDs on a closed database")
	}

	noTable, _ := internalDB(t)
	exec(t, noTable, `DROP TABLE matter_client_entries`)
	n := New(noTable)
	if _, err := n.LoadEntry(ctx, "n", rec); err == nil {
		t.Error("LoadEntry without the entries table")
	}
	if err := n.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{rec: {0: {1}}}); err == nil {
		t.Error("SaveEntries without the entries table")
	}
	if err := n.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{codeEntry: {0: {1}}}); err == nil {
		t.Error("SaveEntries of a secret without the entries table")
	}
	if err := n.EraseEntries(ctx, "n", rec); err == nil {
		t.Error("EraseEntries without the entries table")
	}
	if _, err := n.NodeIDs(ctx); err == nil {
		t.Error("NodeIDs without the entries table")
	}
}

// TestV3Entry holds v3Entry to v4.up.sql's CASE: the four v3 cluster ids
// of endpoint 0, the secret attributes apart, and nothing else.
func TestV3Entry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
		attr    datatype.AttributeID
		want    string
	}{
		{0, v3SettingsCluster, 3, "settings"},
		{0, v3RecordCluster, 24, "record"},
		{0, v3ICDCluster, 0, "icd.keys"},
		{0, v3ICDCluster, 1, "icd.keys"},
		{0, v3ICDCluster, 2, "icd"},
		{0, v3OnboardingCluster, 0, "onboarding.code"},
		{0, v3OnboardingCluster, 1, "onboarding"},
		{0, 0x0006, 0, ""},
		{1, v3OnboardingCluster, 0, ""},
	} {
		got, ok := v3Entry(c.ep, c.cluster, c.attr)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("v3Entry(%d, 0x%X, %d) = %q, %v; want %q", c.ep, c.cluster, c.attr, got, ok, c.want)
		}
	}
}

// TestSealedImageValue: a value of the image a release before v4 sealed
// opens through Load under the sealer (sealAAD), is store.ErrNoSealer
// without one and store.ErrUnseal under another key; NewSealed refuses
// such a value when it is no v3 entry, and one that does not open, and
// moves nothing.
func TestSealedImageValue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, _ := internalDB(t)
	k := internalSealer(t, 1)
	v, err := k.Seal([]byte{0x2A}, sealAAD("n", 1, 6, 0))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 1, 6, 0, ?, 1)`, v)
	if eps, err := (&Store{db: db, sealer: k}).Load(ctx, "n"); err != nil || !bytes.Equal(eps[0].Clusters[0].Values[0], []byte{0x2A}) {
		t.Errorf("Load under the key = %+v, %v", eps, err)
	}
	if _, err := New(db).Load(ctx, "n"); !errors.Is(err, store.ErrNoSealer) {
		t.Errorf("Load without a sealer = %v, want store.ErrNoSealer", err)
	}
	if _, err := (&Store{db: db, sealer: internalSealer(t, 2)}).Load(ctx, "n"); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("Load under another key = %v, want store.ErrUnseal", err)
	}
	if _, err := NewSealed(ctx, db, k); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("NewSealed over a sealed value of no v3 entry = %v, want store.ErrUnseal", err)
	}

	wrong, _ := internalDB(t)
	code, err := internalSealer(t, 2).Seal([]byte("MT:X"), sealAAD("n", 0, v3OnboardingCluster, 0))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, wrong, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 0, ?, 0, ?, 1)`, v3OnboardingCluster, code)
	tx, err := wrong.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if n, err := moveSealedV3Values(ctx, tx, k); !errors.Is(err, store.ErrUnseal) || n != 0 {
		t.Errorf("moveSealedV3Values under another key = %d, %v; want store.ErrUnseal", n, err)
	}
}

// sealFailing is a sealer that opens under its key and refuses to seal.
type sealFailing struct{ store.Sealer }

var errSealRefused = errors.New("seal refused")

func (sealFailing) Seal([]byte, []byte) ([]byte, error) { return nil, errSealRefused }

// TestSealedEntryRefusals: an unmarked registry whose sealed entry does
// not open under the sealer fails NewSealed with store.ErrUnseal; on a
// marked registry a value v3 sealed under another key fails the move and
// stays, and a move the database refuses fails NewSealed; Reseal over an
// entry that does not open under the old key is store.ErrUnseal; a move
// whose Seal fails writes nothing.
func TestSealedEntryRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	k1, k2 := internalSealer(t, 1), internalSealer(t, 2)

	unmarked, _ := internalDB(t)
	v, err := k2.Seal([]byte("MT:X"), entryAAD("n", codeEntry.Name(), 0))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, unmarked, `INSERT INTO matter_client_entries(node_id, entry, field, value, sealed) VALUES('n', 'onboarding.code', 0, ?, 1)`, v)
	if _, err := NewSealed(ctx, unmarked, k1); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("NewSealed over a sealed entry of another key = %v, want store.ErrUnseal", err)
	}

	v3Value := func(t *testing.T, k store.Sealer) []byte {
		t.Helper()
		b, err := k.Seal([]byte("MT:V3"), sealAAD("n", 0, v3OnboardingCluster, 0))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	marked, _ := internalDB(t)
	if _, err := NewSealed(ctx, marked, k1); err != nil {
		t.Fatal(err)
	}
	exec(t, marked, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 0, ?, 0, ?, 1)`, v3OnboardingCluster, v3Value(t, k2))
	if _, err := NewSealed(ctx, marked, k1); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("NewSealed over a v3 value of another key = %v, want store.ErrUnseal", err)
	}
	var left int
	if err := marked.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_values WHERE sealed = 1`).Scan(&left); err != nil || left != 1 {
		t.Errorf("the refused move left %d sealed values, %v; want the one", left, err)
	}

	refused, _ := internalDB(t)
	if _, err := NewSealed(ctx, refused, k1); err != nil {
		t.Fatal(err)
	}
	exec(t, refused, `INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value, sealed) VALUES('n', 0, ?, 0, ?, 1)`, v3OnboardingCluster, v3Value(t, k1))
	exec(t, refused, `CREATE TRIGGER refuse BEFORE INSERT ON matter_client_entries BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	if _, err := NewSealed(ctx, refused, k1); err == nil {
		t.Error("NewSealed whose move the database refuses succeeded")
	}
	tx, err := refused.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := moveSealedV3Values(ctx, tx, sealFailing{k1}); !errors.Is(err, errSealRefused) || n != 0 {
		t.Errorf("a move whose Seal fails = %d, %v; want the sealer's error", n, err)
	}
	_ = tx.Rollback()

	corrupt, _ := internalDB(t)
	s, err := NewSealed(ctx, corrupt, k1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEntries(ctx, "n", map[store.SettingKey]map[uint32][]byte{codeEntry: {0: []byte("MT:Y")}}); err != nil {
		t.Fatal(err)
	}
	exec(t, corrupt, `UPDATE matter_client_entries SET value = x'00' WHERE entry = 'onboarding.code'`)
	if err := Reseal(ctx, corrupt, k1, k2); !errors.Is(err, store.ErrUnseal) {
		t.Errorf("Reseal over an entry that does not open = %v, want store.ErrUnseal", err)
	}
}

// TestAWriteTheDatabaseRefusesChangesNothing: a write of several rows of which the
// database refuses a later one leaves the node as it was, a clear entry, a secret and
// the image alike.
func TestAWriteTheDatabaseRefusesChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	record := store.Setting("record")
	type fields = map[store.SettingKey]map[uint32][]byte
	for name, tc := range map[string]struct {
		refuse string
		write  func(s *Store) error
	}{
		"a field": {
			`INSERT ON matter_client_entries WHEN NEW.entry = 'record' AND NEW.field = 2`,
			func(s *Store) error { return s.SaveEntries(ctx, "n", fields{record: {1: {8}, 2: {9}}}) },
		},
		"the removal of a field": {
			`DELETE ON matter_client_entries`,
			func(s *Store) error { return s.SaveEntries(ctx, "n", fields{record: {0: {8}, 1: nil}}) },
		},
		"a sealed field": {
			`INSERT ON matter_client_entries WHEN NEW.sealed = 1 AND NEW.field = 2`,
			func(s *Store) error { return s.SaveEntries(ctx, "n", fields{codeEntry: {0: {8}, 2: {9}}}) },
		},
		"the version of the image": {
			`INSERT ON matter_client_versions`,
			func(s *Store) error {
				return s.Save(ctx, "n", 1, 6, map[datatype.AttributeID][]byte{0: {8}}, nil)
			},
		},
		"the node's removal": {
			`DELETE ON matter_client_entries`,
			func(s *Store) error { return s.EraseNode(ctx, "n") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db, _ := internalDB(t)
			s, err := NewSealed(ctx, db, internalSealer(t, 1))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SaveEntries(ctx, "n", fields{record: {0: {1}, 1: {2}}, codeEntry: {0: {3}}}); err != nil {
				t.Fatal(err)
			}
			if err := s.Save(ctx, "n", 1, 6, map[datatype.AttributeID][]byte{0: {4}}, nil); err != nil {
				t.Fatal(err)
			}
			before := dumpTables(t, db)
			exec(t, db, `CREATE TRIGGER refuse BEFORE `+tc.refuse+` BEGIN SELECT RAISE(ABORT, 'refused'); END`)
			if err := tc.write(s); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("the write = %v, want the database's refusal", err)
			}
			if after := dumpTables(t, db); after != before {
				t.Errorf("the registry after the refusal:\n%s\nwant\n%s", after, before)
			}
		})
	}
}
