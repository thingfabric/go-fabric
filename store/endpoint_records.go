// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"fmt"
)

// endpointKeyedTables are the tables of the schema with an endpoint_key
// column (TestEndpointKeyedStateIsTheSchemas).
var endpointKeyedTables = []string{
	doorLockUserTable,
	doorLockCredentialTable,
	doorLockScheduleTable,
	"matter_thermostat_presets",
}

// endpointKeyedSettings are the settings roots this package keeps an
// endpoint's state under: the root and the endpoint's key
// (TestEndpointKeyedStateIsTheSchemas).
var endpointKeyedSettings = []string{
	settingDoorLockSaved,
	thermostatSuggestionsKeyRoot,
	thermostatOverrideKeyRoot,
}

// DeleteEndpointRecords implements [EndpointRecords]. Under a sealer the
// deleted credentials were sealed; without one their bytes stay in the
// file's free pages until a [Scrub], as those of every deleted row.
func (s *Store) DeleteEndpointRecords(ctx context.Context, endpointKeys ...string) error {
	if len(endpointKeys) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: delete endpoint records: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, key := range endpointKeys {
		for _, table := range endpointKeyedTables {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE endpoint_key = ?`, key); err != nil { //nolint:gosec // table names are the package's constants
				return fmt.Errorf("store: delete endpoint records: %s: %w", table, err)
			}
		}
		for _, root := range endpointKeyedSettings {
			if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key = ?`, root+key); err != nil {
				return fmt.Errorf("store: delete endpoint records: %s: %w", root+key, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: delete endpoint records: commit: %w", err)
	}
	return nil
}
