// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// ErrNoStore is the refusal of a database that was to hold a store already
// and holds none: the file is missing or empty, or nothing ever ran on it. A
// node (node.StorePath.MustExist, node.StoreDB.MustExist) and a controller
// (controller.Config.DBMustExist) return it instead of starting anew.
var ErrNoStore = errors.New("store: the database holds no store of an earlier start")

// State is what [Inspect] found in a database.
type State struct {
	// Path is the database's file as SQLite names it, "" for one in memory.
	Path string
	// Initialized reports that an earlier start set a store up in it. False
	// means a role built on it now starts anew, without the fabrics, keys and
	// numbers an earlier database may have held.
	Initialized bool
}

// Inspect tells whether db holds the store of an earlier start, and writes
// nothing. It has to be asked before [Apply], or a migration tool of the
// host's, creates the tables: afterwards an empty database looks like one
// that was set up.
//
// The sign is the schema version [Upgrade] stamps, which [Store.Erase] keeps:
// a store that was reset on purpose is still one. A database a release
// before the stamp wrote is known by its rows, a fabric or a setting.
func Inspect(ctx context.Context, db *sql.DB) (State, error) {
	var st State
	var seq int
	var schema string
	if err := db.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &schema, &st.Path); err != nil {
		return State{}, fmt.Errorf("store: inspect: database list: %w", err)
	}
	tables, err := tableColumns(ctx, db)
	if err != nil {
		return State{}, fmt.Errorf("store: inspect: %w", err)
	}
	for _, sign := range []struct{ table, where string }{
		{"matter_metadata", `key = '` + metadataKeySchemaVersion + `'`},
		{"matter_fabrics", `1`},
		{"matter_settings", `1`},
	} {
		if tables[sign.table] == nil {
			continue
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+sign.table+` WHERE `+sign.where+`)`).Scan(&st.Initialized); err != nil { //nolint:gosec // the lines above
			return State{}, fmt.Errorf("store: inspect %s: %w", sign.table, err)
		}
		if st.Initialized {
			break
		}
	}
	return st, nil
}

func init() { storeseam.FileExists = fileExists }

// fileExists reports whether there is a database file with content at path or a
// decided [Restore] the next open puts there.
func fileExists(path string) (bool, error) {
	for _, p := range []string{path, path + restorePendingSuffix} {
		if info, err := os.Stat(p); err == nil {
			if info.Size() > 0 {
				return true, nil
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}
