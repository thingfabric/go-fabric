// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// openWALFile opens a store database in a directory of its own.
func openWALFile(t *testing.T) (db *sql.DB, dir string) {
	t.Helper()
	dir = t.TempDir()
	db, err := store.OpenSQLite(filepath.Join(dir, "matter.db"), walMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatal(err)
	}
	return db, dir
}

// TestNewSealedLeavesNoSecretDeletedBefore: the first NewSealed scrubs the
// file also when no row is in clear, so the key of a fabric removed before
// the sealing is in none of its files.
func TestNewSealedLeavesNoSecretDeletedBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, dir := openWALFile(t)
	s := store.New(db)
	idx, err := s.AddFabric(ctx, newFabricRecord(0, 1))
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("the-removed-fabric's-private-key")
	if err := s.UpsertIdentity(ctx, store.IdentityRecord{FabricIndex: idx, NOC: []byte{1}, PrivateKey: key, IPK: bytes.Repeat([]byte{7}, 16)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveFabric(ctx, idx); err != nil {
		t.Fatal(err)
	}
	if len(filesHolding(t, dir, string(key))) == 0 {
		t.Fatal("no file holds the removed fabric's key: the test shows nothing")
	}
	sealed, err := store.NewSealed(ctx, db, testSealer(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	if owed, err := sealed.ScrubOwed(ctx); err != nil || owed {
		t.Errorf("ScrubOwed = %v, %v; want false", owed, err)
	}
	if hits := filesHolding(t, dir, string(key)); len(hits) > 0 {
		t.Errorf("the key removed before the sealing is still in %v", hits)
	}
}

// TestAdoptSecretSettingLeavesNoFormerValue: an adoption leaves the clear
// value in none of the database's files; one whose scrub a reader stops
// still returns the value, says that the scrub is owed, and the next
// NewSealed runs it.
func TestAdoptSecretSettingLeavesNoFormerValue(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		t.Run(map[bool]string{false: "scrubbed", true: "a reader holds the -wal"}[blocked], func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, dir := openWALFile(t)
			db.SetMaxOpenConns(1)
			if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
				t.Fatal(err)
			}
			const value = "the-host's-signing-key-in-clear"
			if err := store.New(db).SetSetting(ctx, hostSecret, value); err != nil {
				t.Fatal(err)
			}
			s := sealedOver(t, db)
			var tx *sql.Tx
			if blocked {
				reader, err := store.OpenSQLite(filepath.Join(dir, "matter.db"), walMode)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = reader.Close() }()
				if tx, err = reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				var rows int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM matter_settings`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			v, ok, err := store.AdoptSecretSetting(ctx, s, hostSecret, slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil || !ok || v != value {
				t.Fatalf("the adoption = %q, %v, %v", v, ok, err)
			}
			if owed, err := s.ScrubOwed(ctx); err != nil || owed != blocked {
				t.Errorf("ScrubOwed after the adoption = %v, %v; want %v", owed, err, blocked)
			}
			if got := strings.Contains(logs.String(), "matter.store.seal_scrub_owed"); got != blocked {
				t.Errorf("an owed scrub logged: %v, want %v\n%s", got, blocked, logs.String())
			}
			if blocked {
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				s = sealedOver(t, db)
				if owed, err := s.ScrubOwed(ctx); err != nil || owed {
					t.Errorf("ScrubOwed after the next NewSealed = %v, %v; want false", owed, err)
				}
			}
			for _, form := range []string{value, base64.StdEncoding.EncodeToString([]byte(value))} {
				if hits := filesHolding(t, dir, form); len(hits) > 0 {
					t.Errorf("the value in clear is still in %v", hits)
				}
			}
		})
	}
}
