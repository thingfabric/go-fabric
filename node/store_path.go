// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"database/sql"
	"fmt"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// openStorePath opens the SQLite file at path for [Store].Path with the
// module's opener ([store.OpenSQLite]: escaped `file:` URI, foreign keys
// and busy timeout on every connection, a new file created 0600) in the
// write-ahead log, as controller.OpenDB opens a controller's; the
// node owns the handle and closes it on [Node.Stop]. With mustExist a path
// without a file, or with an empty one, is [store.ErrNoStore], and nothing is
// written there.
func openStorePath(path string, mustExist bool) (*sql.DB, error) {
	if mustExist {
		if ok, err := storeseam.FileExists(path); err != nil {
			return nil, fmt.Errorf("node: open store %q: %w", path, err)
		} else if !ok {
			return nil, fmt.Errorf("node: open store %q: %w: the file is missing or empty", path, store.ErrNoStore)
		}
	}
	db, err := store.OpenSQLite(path, "journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("node: open store %q: %w", path, err)
	}
	return db, nil
}
