// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// The steps of store/backup that are not an operation for a host: they stand
// between a lock and its release.
func init() {
	storeseam.Hold = hold
	storeseam.CheckSnapshot = checkSound
	storeseam.CheckStore = checkStore
	storeseam.Raise = raiseInPlace
	storeseam.ResetPending = resetPending
	storeseam.StartMark = func(ctx context.Context, db *sql.DB) (string, bool, error) { return startMark(ctx, db) }
	storeseam.StartMarkAlone = startMarkAlone
	storeseam.MarkStart = markStart
	storeseam.Look = look
	storeseam.Schemas = append(storeseam.Schemas, storeseam.Schema{Name: "store", State: schemaState})
	storeseam.Secrets = append(storeseam.Secrets, storeseam.Secret{State: secretState})
}

// hold is [storeseam.Hold].
func hold(path string) (*storeseam.Held, error) {
	key, release, err := acquireLockExclusive(path)
	if err != nil {
		return nil, err
	}
	if err := finishRestore(key, nil); err != nil {
		release()
		return nil, fmt.Errorf("store: finish the restore of %q: %w", path, err)
	}
	removeLeftovers(key)
	return &storeseam.Held{
		Path:    key,
		Release: release,
		Restore: func(ctx context.Context, snapshot, decision string, steps func(string) bool) error {
			return restoreHeld(ctx, snapshot, key, decision, steps)
		},
		RestoredFor: func(ctx context.Context, decision string) (bool, error) { return restoredFor(ctx, key, decision) },
		Open: func() (*sql.DB, error) {
			conn, err := sqliteConnector(key, nil)
			if err != nil {
				return nil, fmt.Errorf("store: open sqlite %q: %w", path, err)
			}
			return sql.OpenDB(&lockedConnector{Connector: conn, path: key, release: func() {}}), nil
		},
	}, nil
}

// checkStore is [storeseam.CheckStore].
func checkStore(ctx context.Context, db *sql.DB) (whole, empty bool, err error) {
	tables, verdict, err := integrity(ctx, db)
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return false, false, nil
		}
	}
	if err != nil {
		return false, false, err
	}
	return verdict == "ok", tables == 0, nil
}

// schemaState is the [storeseam.Schema] of the matter_* tables.
func schemaState(ctx context.Context, db *sql.DB) (there bool, version int64, due bool, err error) {
	tables, err := tableColumns(ctx, db)
	if err != nil || tables["matter_fabrics"] == nil {
		return false, 0, false, err
	}
	version, err = schemaStamp(ctx, db)
	return true, version, version < SchemaVersion, err
}

// look is [storeseam.Look]. A file without a log or a journal is the whole database and
// read where it is; otherwise a copy is.
func look(ctx context.Context, path string, read func(db *sql.DB) error) (err error) {
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(path + suffix); err == nil && info.Size() > 0 {
			return readCopy(ctx, path, read)
		}
	}
	return lookAlone(path, read)
}

// lookAlone reads the database file at path as if it had no log and no journal.
func lookAlone(path string, read func(db *sql.DB) error) (err error) {
	conn, err := sqlite.NewConnector(fileDSN(path, "mode=ro&immutable=1"))
	if err != nil {
		return err
	}
	db := sql.OpenDB(conn)
	defer func() { err = errors.Join(err, db.Close()) }()
	return read(db)
}

// secretState is the [storeseam.Secret] of what [NewSealed] seals. The seal canary marks a
// sealed database.
func secretState(ctx context.Context, db *sql.DB) (storeseam.SecretState, error) {
	tables, err := tableColumns(ctx, db)
	if err != nil || tables["matter_fabrics"] == nil && tables["matter_settings"] == nil {
		return storeseam.SecretNone, err
	}
	if tables["matter_settings"] == nil || tables["matter_metadata"] == nil {
		return storeseam.SecretClear, nil
	}
	var canary int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_settings WHERE key = ?`, settingSealCanary).Scan(&canary); err != nil || canary == 0 {
		return storeseam.SecretClear, err
	}
	if owed, err := New(db).ScrubOwed(ctx); err != nil || owed {
		return storeseam.SecretScrubOwed, err
	}
	return storeseam.SecretSafe, nil
}
