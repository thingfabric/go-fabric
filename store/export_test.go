// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import "database/sql"

// SealedWithoutCheck is a sealed Store on db that skips NewSealed — its
// key check and its upgrade — so a test reads a sealed database under
// another key row by row.
func SealedWithoutCheck(db *sql.DB, s Sealer) *Store { return &Store{db: db, sealer: s} }

// FabricOwnedTables are the tables with a foreign key that RemoveFabric deletes
// a fabric's rows from.
func FabricOwnedTables() []string { return append([]string(nil), fabricOwnedTables...) }

// SettingSealCanary is the reserved settings key of the seal mark.
const SettingSealCanary = settingSealCanary

// RebuildGroupKeyMap is rebuildGroupKeyMap, the step an upgrade that lost the
// race for the write lock still runs.
var RebuildGroupKeyMap = rebuildGroupKeyMap

// ApplyScript is applyScript, for the rollback test.
var ApplyScript = applyScript
