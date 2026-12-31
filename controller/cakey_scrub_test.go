// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"database/sql"
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/store"
)

// filesHolding names the files of dir whose bytes contain needle.
func filesHolding(t *testing.T, dir, needle string) []string {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var hits []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name())) //nolint:gosec // the test's own temp directory
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(needle)) {
			hits = append(hits, f.Name())
		}
	}
	return hits
}

// storedRootKey runs a controller that keeps its root key in db once and
// returns that key as a signer, and its private part as the record encodes
// it, which some file of dir holds.
func storedRootKey(t *testing.T, db *sql.DB, dir string, intermediate bool) (key *ecdsa.PrivateKey, encoded string) {
	t.Helper()
	ctx := context.Background()
	cfg := config(db)
	cfg.IntermediateCA = intermediate
	c, err := controller.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := ca.SettingStore{Settings: store.New(db)}.Load(ctx)
	if err != nil || !ok || stored.RootKeyPair == nil {
		t.Fatalf("the stored CA: %v, %v; want one with its root key pair", ok, err)
	}
	key, err = ecdsa.ParseRawPrivateKey(elliptic.P256(), stored.RootKeyPair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	encoded = base64.StdEncoding.EncodeToString(stored.RootKeyPair.PrivateKey)
	if len(filesHolding(t, dir, encoded)) == 0 {
		t.Fatal("no file holds the stored root key in the form the test looks for")
	}
	return key, encoded
}

// TestNewCAKeyLeavesNoFormerRootKey: once Config.CAKey keeps the root key,
// New leaves the stored one's bytes in none of the database's files — while
// the controller runs, not only once it is closed — in the WAL mode and the
// rollback journal's, with and without an ICAC.
func TestNewCAKeyLeavesNoFormerRootKey(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"WAL", "DELETE", "PERSIST"} {
		for name, intermediate := range map[string]bool{"root": false, "root and ICAC": true} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				dir := t.TempDir()
				db, err := store.OpenSQLite(filepath.Join(dir, "controller.db"), "journal_mode("+mode+")")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				key, encoded := storedRootKey(t, db, dir, intermediate)
				cfg := config(db)
				cfg.IntermediateCA, cfg.CAKey = intermediate, key
				c, err := controller.New(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				if hits := filesHolding(t, dir, encoded); len(hits) > 0 {
					t.Errorf("the root key the signer keeps is still in %v while the controller runs", hits)
				}
				if owed, err := store.New(db).ScrubOwed(ctx); err != nil || owed {
					t.Errorf("ScrubOwed = %v, %v; want false", owed, err)
				}
				if err := c.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if hits := filesHolding(t, dir, encoded); len(hits) > 0 {
					t.Errorf("the root key the signer keeps is still in %v after Close", hits)
				}
			})
		}
	}
}

// TestNewCAKeyScrubStaysOwed: a scrub a reader of the -wal stops does not
// fail New; it stays owed, is logged, and the next New — the database has no
// sealer, and the record no key any more — runs it.
func TestNewCAKeyScrubStaysOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "controller.db")
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key, encoded := storedRootKey(t, db, dir, false)
	// One connection whose blocked checkpoint answers at once.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	reader, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var rows int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM matter_settings`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	run := func() (logged int) {
		t.Helper()
		var logs bytes.Buffer
		cfg := config(db)
		cfg.CAKey, cfg.Logger = key, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
		c, err := controller.New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Close(ctx); err != nil {
			t.Fatal(err)
		}
		return strings.Count(logs.String(), "matter.store.seal_scrub_owed")
	}
	if n := run(); n != 1 {
		t.Errorf("the scrub a reader stopped was logged %d times, want once", n)
	}
	if owed, err := store.New(db).ScrubOwed(ctx); err != nil || !owed {
		t.Errorf("ScrubOwed with the reader there = %v, %v; want true", owed, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := run(); n != 0 {
		t.Errorf("the next New logged an owed scrub %d times, want none", n)
	}
	if owed, err := store.New(db).ScrubOwed(ctx); err != nil || owed {
		t.Errorf("ScrubOwed after the next New = %v, %v; want false", owed, err)
	}
	if hits := filesHolding(t, dir, encoded); len(hits) > 0 {
		t.Errorf("the root key the signer keeps is still in %v after the next New", hits)
	}
}
