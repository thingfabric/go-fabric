// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"context"
	"database/sql"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// A program that links the registry migrates it, so a backup of a database before its
// migration looks at it too (storeseam.Schemas), and judges what its copies give away.
func init() {
	storeseam.Schemas = append(storeseam.Schemas, storeseam.Schema{Name: "registry", State: schemaState})
	storeseam.Secrets = append(storeseam.Secrets, storeseam.Secret{State: secretState})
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

// secretState is the [storeseam.Secret] of what [NewSealed] seals. The seal canary marks a
// sealed registry.
func secretState(ctx context.Context, db *sql.DB) (storeseam.SecretState, error) {
	if there, err := hasColumn(ctx, db, "matter_client_values", "value"); err != nil || !there {
		return storeseam.SecretNone, err
	}
	if there, err := hasColumn(ctx, db, "matter_client_metadata", "key"); err != nil || !there {
		return storeseam.SecretClear, err
	}
	var canary int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_metadata WHERE key = ?`, metadataKeySealCanary).Scan(&canary); err != nil || canary == 0 {
		return storeseam.SecretClear, err
	}
	if owed, err := New(db).ScrubOwed(ctx); err != nil || owed {
		return storeseam.SecretScrubOwed, err
	}
	return storeseam.SecretSafe, nil
}
