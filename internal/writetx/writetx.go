// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package writetx runs a schema upgrade step under SQLite's write lock: a step
// that looks before it writes looks again there, so of two upgrades of one
// database the later one finds the work done.
package writetx

import (
	"context"
	"database/sql"
	"fmt"
)

// Run calls fn on one connection of db inside a transaction that holds the
// write lock from its start, whatever the handle's DSN says of transactions,
// and commits it when fn succeeds. The lock is waited for as long as the
// connection's busy_timeout allows. fn uses conn alone: db may have no second
// connection to give.
func Run(ctx context.Context, db *sql.DB, fn func(conn *sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("take the write lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			// Also when ctx ended: the connection goes back to the pool.
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}
