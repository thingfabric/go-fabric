// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package writetx_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"thingfabric.dev/go-fabric/internal/writetx"
)

// open is a handle on path that begins its transactions as readers and waits
// for no lock.
func open(t *testing.T, path string) *sql.DB {
	t.Helper()
	dsn := url.URL{Scheme: "file", OmitHost: true, Path: path}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestRun: the write lock is held while fn looks, fn's work is kept when it
// succeeds and undone when it fails or the context ends, and the connection is
// usable afterwards.
func TestRun(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.db")
	a, b := open(t, path), open(t, path)
	ctx := t.Context()
	insert := func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO t VALUES (1)`)
		return err
	}
	if err := writetx.Run(ctx, a, func(conn *sql.Conn) error {
		if err := writetx.Run(ctx, b, func(*sql.Conn) error { return nil }); err == nil {
			t.Error("a second writer got the lock beside the first")
		}
		_, err := conn.ExecContext(ctx, `CREATE TABLE t (n INTEGER)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := writetx.Run(ctx, b, insert); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("failed")
	if err := writetx.Run(ctx, a, func(conn *sql.Conn) error { return errors.Join(insert(conn), failed) }); !errors.Is(err, failed) {
		t.Errorf("fn's error: %v", err)
	}
	ending, cancel := context.WithCancel(ctx)
	if err := writetx.Run(ending, a, func(conn *sql.Conn) error { defer cancel(); return insert(conn) }); !errors.Is(err, context.Canceled) {
		t.Errorf("a context that ended before the commit: %v", err)
	}
	if err := writetx.Run(ending, a, insert); !errors.Is(err, context.Canceled) {
		t.Errorf("an ended context: %v", err)
	}
	var n int
	if err := a.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows, %v; want the committed one", n, err)
	}
}
