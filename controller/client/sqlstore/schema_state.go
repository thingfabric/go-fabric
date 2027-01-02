// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// A program that links the registry migrates it, so a backup of a database before its
// migration looks at it too (storeseam.Schemas).
func init() {
	storeseam.Schemas = append(storeseam.Schemas, storeseam.Schema{Name: "registry", State: schemaState})
}

// schemaState is the [storeseam.Schema] of the matter_client_* tables.
func schemaState(ctx context.Context, db *sql.DB) (there bool, version int64, due bool, err error) {
	if there, err = hasColumn(ctx, db, "matter_client_values", "value"); err != nil || !there {
		return false, 0, false, err
	}
	if version, err = schemaStamp(ctx, db); err != nil {
		return true, 0, false, err
	}
	step, err := nextStep(ctx, db)
	return true, version, step != "" && version <= SchemaVersion, err
}
