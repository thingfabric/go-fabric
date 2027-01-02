// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// settingStart tells a start (store/backup) whether the file of a store is the one the
// start before it left: a name drawn at each start, which its marker has as well. A copy
// [Snapshot] made has [storeseam.MarkCopy] instead, and a store whose numbers were raised
// [storeseam.MarkRestored].
const settingStart Setting = "store.start"

// execer is what a write needs of a database or of a transaction on it.
type execer interface {
	querier
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// startMark is [storeseam.StartMark].
func startMark(ctx context.Context, q querier) (mark string, can bool, err error) {
	var there int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return "", false, err
	}
	err = q.QueryRowContext(ctx, `SELECT value FROM matter_settings WHERE key = ?`, settingStart.Name()).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return mark, err == nil, err
}

// startMarkAlone is [storeseam.StartMarkAlone].
func startMarkAlone(ctx context.Context, path string) (mark string, err error) {
	err = lookAlone(path, func(db *sql.DB) (err error) {
		mark, _, err = startMark(ctx, db)
		return err
	})
	return mark, err
}

// setStartMark writes the mark of a database that has settings.
func setStartMark(ctx context.Context, db execer, mark string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO matter_settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		settingStart.Name(), mark)
	return err
}

// markStart is [storeseam.MarkStart].
func markStart(ctx context.Context, db *sql.DB, mark string) (can bool, err error) {
	if err := checkSchemaStamp(ctx, db); err != nil {
		return true, err
	}
	if _, can, err = startMark(ctx, db); err != nil || !can {
		return err != nil, err
	}
	return true, setStartMark(ctx, db, mark)
}

// markCopy marks the file name, which nobody else has, as a copy.
func markCopy(ctx context.Context, name string) (err error) {
	db, err := openPlain(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, can, err := startMark(ctx, db); err != nil || !can {
		return err
	}
	if err := setStartMark(ctx, db, storeseam.MarkCopy); err != nil {
		return fmt.Errorf("mark the copy: %w", err)
	}
	return nil
}
