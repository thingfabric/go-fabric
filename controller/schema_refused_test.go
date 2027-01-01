// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/store"
)

// schemaText is every object of the database as SQLite records it, and the
// rows of the registry's first table.
func schemaText(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_schema ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var values int
	if err := db.QueryRow(`SELECT COUNT(*) FROM matter_client_values WHERE node_id = 'peer1'`).Scan(&values); err != nil {
		t.Fatal(err)
	}
	return strings.Join(append(out, "rows: "+strings.Repeat("*", values)), "\n")
}

// A database New refuses is not written, whichever of the two schemas on it
// is the reason: the registry of an earlier release keeps its rows where that
// release reads them, and the credential store is not migrated for a registry
// this release cannot read.
func TestNewWritesNothingIntoADatabaseItRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pragmas []string
		after   string
		want    error
	}{
		{"foreign keys off", []string{"foreign_keys(0)"}, ``, store.ErrForeignKeysOff},
		{"a newer credential store", nil, `CREATE TABLE matter_metadata (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
			INSERT INTO matter_metadata VALUES ('store.schema_version', 1000)`, store.ErrSchemaNewer},
		{"a newer registry", nil, `INSERT INTO matter_client_metadata(key, value) VALUES ('sqlstore.schema_version', 1000)`, store.ErrSchemaNewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "c.db"), tc.pragmas...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			for _, m := range sqlstore.Migrations()[:3] {
				if _, err := db.Exec(m.Up); err != nil {
					t.Fatal(err)
				}
			}
			// A node's record as v3 kept it, which v4 moves.
			if _, err := db.Exec(`INSERT INTO matter_client_values(node_id, endpoint, cluster, attribute, value) VALUES ('peer1', 0, 4294967294, 0, x'00')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(tc.after); err != nil {
				t.Fatal(err)
			}
			before := schemaText(t, db)
			cfg := fabrictest.NewSite(t, fabrictest.Options{}).ControllerConfig(fabrictest.ControllerOptions{})
			cfg.DB = db
			c, err := controller.New(t.Context(), cfg)
			if err == nil {
				_ = c.Close(t.Context())
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("New = %v, want %v", err, tc.want)
			}
			if after := schemaText(t, db); after != before {
				t.Errorf("the refused database changed:\n%s\n--- was\n%s", after, before)
			}
		})
	}
}
