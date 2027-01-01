// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bytes"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// TestFactoryResetWhoseScrubAReaderBlocksStillPins: another connection
// holds a read transaction on the node's WAL database, so the scrub's
// checkpoint cannot truncate the -wal. The erase committed, so the reset
// still pins a fresh UniqueID; the error says the rows are gone and only
// the scrub is missing. Before, the scrub's error read as a failed erase,
// no pin was written, and the node came back serving the UniqueID it
// derived before the reset.
func TestFactoryResetWhoseScrubAReaderBlocksStillPins(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// One connection whose blocked checkpoint answers at once (the
	// opener's 5 s busy timeout would only make the test wait).
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	n, err := node.New(ctx, minimalConfig(db))
	if err != nil {
		t.Fatal(err)
	}
	resetLifecycle(t, n, true)
	before, ok, err := store.New(db).GetSetting(ctx, store.SettingUniqueID)
	if err != nil || !ok {
		t.Fatalf("UniqueID pin before the reset: %q %v %v", before, ok, err)
	}

	reader, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	var rows int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM matter_settings`).Scan(&rows); err != nil {
		t.Fatal(err)
	}

	resetErr := n.FactoryReset(ctx)
	if !errors.Is(resetErr, store.ErrScrubIncomplete) {
		t.Fatalf("FactoryReset = %v while a reader held the -wal; want store.ErrScrubIncomplete", resetErr)
	}
	after, ok, err := store.New(db).GetSetting(ctx, store.SettingUniqueID)
	if err != nil || !ok || after == before {
		t.Fatalf("UniqueID pin after the reset: %q %v %v (before %q); want a fresh one — the reset error was %v", after, ok, err, before, resetErr)
	}
	// A start with the reader still there says so and goes on; the one after
	// it has gone finishes the scrub, without a sealer too.
	start := func() string {
		t.Helper()
		var log bytes.Buffer
		cfg := minimalConfig(db)
		cfg.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))
		n, err := node.New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	if log := start(); !strings.Contains(log, "matter.store.seal_scrub_owed") {
		t.Errorf("the start with the reader there logged %q, want the owed scrub", log)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if log := start(); strings.Contains(log, "matter.store.seal_scrub_owed") {
		t.Errorf("the start after the reader left logged %q", log)
	}
	if owed, err := store.New(db).ScrubOwed(ctx); err != nil || owed {
		t.Errorf("ScrubOwed after that start = %v, %v; want settled", owed, err)
	}
}
