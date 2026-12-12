// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"

	// The pure-Go SQLite driver behind [OpenSQLite]. A host that hands the
	// node its own handle (node.StoreDB) picks its driver itself.
	_ "modernc.org/sqlite"
)

// sqliteDriver is the database/sql driver name modernc.org/sqlite
// registers.
const sqliteDriver = "sqlite"

// sqlitePragmas are applied to every connection of the pool
// [OpenSQLite] opens, as the DSN's `_pragma` parameters (a pragma set by a
// statement reaches one pooled connection only): foreign_keys carries the
// store's cascade on fabric removal, busy_timeout makes a contended write
// wait instead of failing — what the reference daemon's openDB set before
// the facade opened the file itself.
var sqlitePragmas = []string{"foreign_keys(1)", "busy_timeout(5000)"}

// sqliteTxLock makes every transaction begun on a pool [OpenSQLite]
// opens — except one begun with [database/sql.TxOptions].ReadOnly — a
// BEGIN IMMEDIATE (modernc.org/sqlite's `_txlock`, driver.go:200; read-only
// transactions keep a plain BEGIN, tx.go:27). The store's transactions read
// before they write: a plain BEGIN starts them as read transactions that
// upgrade on the first write, and SQLite refuses an upgrade beside another
// writer with SQLITE_BUSY *without* consulting the busy handler, because
// waiting could deadlock (endpoint/sqlitestore's UpsertEndpointAssigning
// explains the same). Taking the write lock at BEGIN makes a contended
// transaction wait out busy_timeout instead (issue 778).
const sqliteTxLock = "immediate"

// OpenSQLite opens the SQLite database file at path (created on first
// use) with the module's pure-Go driver (modernc.org/sqlite), foreign keys
// on and a busy timeout of 5 s on every pooled connection, plus the
// `_pragma` values in pragmas (journal_mode(WAL), for one). The `file:`
// URI is built with net/url, so a path holding `#`, `?` or `%` names that
// file and keeps the pragmas instead of ending the file name early; a
// relative path stays relative (no authority). The caller owns the
// handle. Every transaction that is not read-only begins IMMEDIATE
// ([sqliteTxLock]), so a transaction that reads before it writes waits
// for a concurrent writer instead of failing. A host that hands the
// module a handle of its own (node.StoreDB, controller Config.DB) should
// open it the same way. It is the module's one SQLite opener: node.StorePath,
// controller.OpenDB, fabrictest and the examples open their files with it.
//
// A file OpenSQLite creates is readable and writable by its owner only
// (0600): it holds the node's private operational keys (a controller's
// CA root key too) unencrypted. SQLite creates the -wal and -shm files
// with the database file's permissions. An existing file keeps the
// permissions it has.
func OpenSQLite(path string, pragmas ...string) (*sql.DB, error) {
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil { //nolint:gosec // the caller's own store path
		_ = f.Close()
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("store: create sqlite %q: %w", path, err)
	}
	dsn := url.URL{
		Scheme:   "file",
		OmitHost: true, // file:rel.db and file:/abs.db — never file://rel.db, whose authority SQLite refuses
		Path:     path,
		RawQuery: url.Values{
			"_pragma": append(append([]string(nil), sqlitePragmas...), pragmas...),
			"_txlock": {sqliteTxLock},
		}.Encode(),
	}
	db, err := sql.Open(sqliteDriver, dsn.String())
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite %q: %w", path, err)
	}
	return db, nil
}
