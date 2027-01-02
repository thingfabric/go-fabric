// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// The root private key leaves a database when a signer takes it over
// ([Config].RootSigner): copies of the file made before still have it.
func init() {
	storeseam.Secrets = append(storeseam.Secrets, storeseam.Secret{State: rootKeyState})
}

// rootKeyState is the [storeseam.Secret] of the root private key under
// [DefaultSettingKey]. A sealed record is no matter of its own: the store's seal answers
// for it.
func rootKeyState(ctx context.Context, db *sql.DB) (storeseam.SecretState, error) {
	var there int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return storeseam.SecretNone, err
	}
	var value string
	err := db.QueryRowContext(ctx, `SELECT value FROM matter_settings WHERE key = ?`, DefaultSettingKey.Name()).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return storeseam.SecretNone, nil
	}
	if err != nil {
		return storeseam.SecretClear, err
	}
	if !json.Valid([]byte(value)) { // sealed
		return storeseam.SecretNone, nil
	}
	var record storedJSON
	if err := json.Unmarshal([]byte(value), &record); err != nil {
		return storeseam.SecretClear, err
	}
	if record.RootKeyPair != nil && len(record.RootKeyPair.PrivateKey) > 0 {
		return storeseam.SecretClear, nil
	}
	if owed, err := store.New(db).ScrubOwed(ctx); err != nil || owed {
		return storeseam.SecretScrubOwed, err
	}
	return storeseam.SecretSafe, nil
}
