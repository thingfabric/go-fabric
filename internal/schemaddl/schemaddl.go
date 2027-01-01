// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package schemaddl reads an idempotent schema script — CREATE … IF NOT EXISTS
// and INSERT OR IGNORE — to tell whether a database still needs it. A store
// whose schema is there is then opened without a write, so a full or read-only
// disk does not keep a service from starting on state it can read.
package schemaddl

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
)

var (
	objectRE = regexp.MustCompile(`(?m)^CREATE (TABLE|(?:UNIQUE )?INDEX) IF NOT EXISTS (\w+)`)
	// seedRE is a seeding statement up to its first value: the table, its
	// first column, the value.
	seedRE     = regexp.MustCompile(`(?m)^INSERT OR IGNORE INTO (\w+)\s*\((\w+)[^)]*\)\s*VALUES\s*\(([^,)]+)`)
	seedHeadRE = regexp.MustCompile(`(?m)^INSERT OR IGNORE`)
)

// Objects are the tables and indexes ddl creates, by name.
func Objects(ddl string) (tables, indexes map[string]bool) {
	tables, indexes = map[string]bool{}, map[string]bool{}
	for _, m := range objectRE.FindAllStringSubmatch(ddl, -1) {
		if m[1] == "TABLE" {
			tables[m[2]] = true
		} else {
			indexes[m[2]] = true
		}
	}
	return tables, indexes
}

// Missing names what of ddl the database lacks, sorted: its tables and
// indexes, and once it has them all the tables without a row ddl seeds. A seed
// is looked for by its statement's first column, which has to be the table's
// primary key; a seed of another shape is an error.
func Missing(ctx context.Context, db *sql.DB, ddl string) ([]string, error) {
	have := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type IN ('table', 'index')`)
	if err != nil {
		return nil, fmt.Errorf("read the schema: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read the schema: %w", err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the schema: %w", err)
	}
	var missing []string
	tables, indexes := Objects(ddl)
	for _, objects := range []map[string]bool{tables, indexes} {
		for name := range objects {
			if !have[name] {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return missing, nil
	}
	return missingSeeds(ctx, db, ddl)
}

func missingSeeds(ctx context.Context, db *sql.DB, ddl string) (missing []string, err error) {
	seeds := seedRE.FindAllStringSubmatch(ddl, -1)
	if n := len(seedHeadRE.FindAllString(ddl, -1)); n != len(seeds) {
		return nil, fmt.Errorf("the schema has %d seeding statements, %d of them readable", n, len(seeds))
	}
	for _, m := range seeds {
		table, column, value := m[1], m[2], m[3]
		var key, seeded bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ? AND pk = 1)`, table, column).Scan(&key); err != nil {
			return nil, fmt.Errorf("read the key of %s: %w", table, err)
		}
		if !key {
			return nil, fmt.Errorf("the seed of %s does not begin with its primary key", table)
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE `+column+` = `+value+`)`).Scan(&seeded); err != nil { //nolint:gosec // the package's own embedded script
			return nil, fmt.Errorf("read the seed of %s: %w", table, err)
		}
		if !seeded {
			missing = append(missing, table)
		}
	}
	return missing, nil
}
