// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestSchemaCreatesEveryTableThePackageQueries is the guard on the reason
// the DDL moved out of testdata/ and into the package: a host feeds
// [store.Schema] to its own migration tool, so an embed that silently comes
// back empty — or a table dropped from the file — must fail here rather
// than at the host's first query.
//
// The table list is derived from the queries in this package, not from the
// file, so removing a CREATE TABLE does not quietly remove its assertion
// too.
func TestSchemaCreatesEveryTableThePackageQueries(t *testing.T) {
	t.Parallel()

	ddl := store.Schema()
	for _, table := range []string{
		"matter_fabrics",
		"matter_node_identities",
		"matter_group_keys",
		"matter_group_key_map",
		"matter_group_table",
		"matter_groupcast_groups",
		"matter_acl_entries",
		"matter_resumption",
		"matter_diagnostics",
		"matter_metadata",
		"matter_settings",
		// No query reads this one since v0.3.0 removed its API; the CREATE
		// stays so every database keeps the same schema (schema.sql).
		"matter_persistent_subscriptions",
		"matter_server_subscriptions",
		"matter_thermostat_presets",
	} {
		if !strings.Contains(ddl, "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("Schema() does not create %s", table)
		}
	}

	// Endpoint identity is keyed on the host's own source identity and
	// lives behind endpoint.Store; a matter_endpoints table appearing here
	// would mean this package had started owning it.
	if strings.Contains(ddl, "CREATE TABLE IF NOT EXISTS matter_endpoints") {
		t.Error("Schema() creates matter_endpoints — that table belongs to endpoint/sqlitestore")
	}
}

// TestApplyIsIdempotent covers the boot path: [store.Apply] is documented as
// safe to call on every start, and a host that believes that only finds out
// on the second run.
func TestApplyIsIdempotent(t *testing.T) {
	t.Parallel()

	db := openTestDB(t) // applies the schema once
	if err := store.Apply(t.Context(), db, nil); err != nil {
		t.Fatalf("second Apply: %v", err)
	}

	// The seeded singleton rows must not have been duplicated by the
	// second pass either — INSERT OR IGNORE, not INSERT.
	var diagnostics int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM matter_diagnostics`).Scan(&diagnostics); err != nil {
		t.Fatalf("count matter_diagnostics: %v", err)
	}
	if diagnostics != 1 {
		t.Errorf("matter_diagnostics holds %d rows after two Apply calls, want the single seeded row", diagnostics)
	}
}
