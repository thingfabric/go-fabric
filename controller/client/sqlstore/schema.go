// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/internal/schemaddl"
	"thingfabric.dev/go-fabric/internal/writetx"
)

// schemaDDL is the DDL this package's queries are written against.
//
//go:embed schema.sql
var schemaDDL string

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Schema returns the DDL of the matter_client_* tables as one idempotent
// SQL script — store.Schema's counterpart for the controller's client
// nodes. A host with its own migration tool feeds it through that tool; a
// host without one calls [Apply].
func Schema() string { return schemaDDL }

// Apply executes [Schema] against db, then [Upgrade]. Every statement is
// idempotent, so it is meant to run on every boot; a database that has the
// whole schema is read, not written. It neither opens the database nor sets
// pragmas.
func Apply(ctx context.Context, db *sql.DB) error {
	missing, err := schemaddl.Missing(ctx, db, schemaDDL)
	if err == nil && len(missing) > 0 {
		_, err = db.ExecContext(ctx, schemaDDL)
	}
	if err != nil {
		return fmt.Errorf("sqlstore: apply schema: %w", err)
	}
	return Upgrade(ctx, db)
}

// Upgrade rewrites what an idempotent CREATE TABLE cannot reach in a
// database an earlier release created; a host that runs [Schema] through
// its own tool still calls it after, so a later step arrives with the
// dependency bump. Steps, in order:
//
//   - matter_client_values gains migration v2's seal mark when it lacks
//     it, with v2's statements (matter_client_metadata, which v2 also
//     creates, comes with the schema's CREATE TABLE IF NOT EXISTS).
//   - matter_client_metadata gains migration v3's data column, which
//     holds the seal canary, when it lacks it, with v3's statement.
//   - migration v4's statements, once, while v4's mark
//     (sqlstore.entries_moved in matter_client_metadata) is absent: they
//     create matter_client_entries when the database lacks it, move the
//     node's own entries out of the image (the values v3 sealed stay until
//     [NewSealed] moves them) and write the mark.
func Upgrade(ctx context.Context, db *sql.DB) error {
	due, err := nextStep(ctx, db)
	if err != nil {
		return fmt.Errorf("sqlstore: upgrade: %w", err)
	}
	if due == "" {
		return nil
	}
	if err := runDueSteps(ctx, db); err != nil {
		return fmt.Errorf("sqlstore: upgrade: %w", err)
	}
	return nil
}

// runDueSteps runs the steps due, all of them or none, each asked for under the
// write lock: another process that upgrades the same file may have run it.
func runDueSteps(ctx context.Context, db *sql.DB) error {
	return writetx.Run(ctx, db, func(conn *sql.Conn) error {
		for range migrationVersions {
			due, err := nextStep(ctx, conn)
			if err != nil || due == "" {
				return err
			}
			if _, err := conn.ExecContext(ctx, mustMigrationFile(due+".up.sql")); err != nil {
				return fmt.Errorf("%s: %w", due, err)
			}
		}
		return nil
	})
}

// nextStep is the first migration version q's database lacks ([Upgrade]), ""
// when it lacks none or has no matter_client_values.
func nextStep(ctx context.Context, q rowQuerier) (string, error) {
	var tables int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'matter_client_values'`).Scan(&tables); err != nil || tables == 0 {
		return "", err
	}
	for _, step := range []struct{ version, table, column string }{
		{"v2", "matter_client_values", "sealed"},
		{"v3", "matter_client_metadata", "data"},
	} {
		if has, err := hasColumn(ctx, q, step.table, step.column); err != nil || !has {
			return step.version, err
		}
	}
	// v4's table comes with the schema's CREATE TABLE IF NOT EXISTS, so
	// its presence says nothing about the move: the step's own mark does.
	// The move runs once and never again — after it, a row of endpoint 0
	// under a v3 cluster id is a reported attribute of the image, which
	// must not become an entry (issue 36).
	var moved int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_client_metadata WHERE key = ?`, metadataKeyEntriesMoved).Scan(&moved); err != nil {
		return "", err
	}
	if moved == 0 {
		return "v4", nil
	}
	return "", nil
}

// rowQuerier is a database or one of its connections.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// metadataKeyEntriesMoved is the matter_client_metadata row migration v4
// writes with its move of the node's own entries; [Upgrade] runs the move
// while it is absent.
const metadataKeyEntriesMoved = "sqlstore.entries_moved"

// hasColumn reports whether q's table has the column.
func hasColumn(ctx context.Context, q rowQuerier, table, column string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// Migration is one versioned step of the matter_client_* schema, for a
// host that runs its own migration tool — the shape of store.Migration,
// declared here because that type's documentation and pin are the device
// tables'.
type Migration struct {
	// Version names the step: "v1", "v2", … in order; never reused, and a
	// released step's text never changes.
	Version string
	// Up moves a database from the previous step to this one.
	Up string
	// Down reverts Up.
	Down string
}

// migrationVersions are the steps, in order:
//
//   - v1 — matter_client_values and matter_client_versions.
//   - v2 — the seal mark of matter_client_values and matter_client_metadata
//     ([NewSealed]).
//   - v3 — matter_client_metadata's data column, the seal canary's.
//   - v4 — matter_client_entries, the node's own entries in a key space
//     of their own (issues 36 and 165).
var migrationVersions = []string{"v1", "v2", "v3", "v4"}

// Migrations returns the schema's steps in order. Applied one after the
// other to an empty database they produce the schema [Apply] produces —
// the same [SchemaFingerprint] — which TestMigrationsMatchApply holds.
func Migrations() []Migration {
	out := make([]Migration, 0, len(migrationVersions))
	for _, v := range migrationVersions {
		out = append(out, Migration{Version: v, Up: mustMigrationFile(v + ".up.sql"), Down: mustMigrationFile(v + ".down.sql")})
	}
	return out
}

func mustMigrationFile(name string) string {
	b, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		panic(fmt.Sprintf("sqlstore: embedded migration %s: %v", name, err))
	}
	return string(b)
}

var schemaTableRE = regexp.MustCompile(`(?m)^CREATE TABLE IF NOT EXISTS (\w+)`)

// schemaTables are the tables [Schema] declares, read from the DDL.
var schemaTables = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	for _, m := range schemaTableRE.FindAllStringSubmatch(schemaDDL, -1) {
		out[m[1]] = true
	}
	return out
})

// SchemaFingerprint returns the SHA-256, hex-encoded, of db's
// matter_client_* schema: each table [Schema] creates and the automatic
// indexes of its keys, as sqlite_schema records them (type, name, table
// and the CREATE statement with identifier quotes dropped and whitespace
// collapsed) — the method of store.SchemaFingerprint. Rows and other
// tables do not count.
func SchemaFingerprint(ctx context.Context, db *sql.DB) (string, error) {
	rs, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_schema`)
	if err != nil {
		return "", fmt.Errorf("sqlstore: read schema: %w", err)
	}
	defer func() { _ = rs.Close() }()
	tables := schemaTables()
	var lines []string
	for rs.Next() {
		var typ, name, tbl, ddl string
		if err := rs.Scan(&typ, &name, &tbl, &ddl); err != nil {
			return "", fmt.Errorf("sqlstore: read schema: %w", err)
		}
		ours := typ == "table" && tables[name] || typ == "index" && tables[tbl] && strings.HasPrefix(name, "sqlite_autoindex_"+tbl+"_")
		if ours {
			lines = append(lines, typ+"|"+name+"|"+tbl+"|"+normaliseDDL(ddl))
		}
	}
	if err := rs.Err(); err != nil {
		return "", fmt.Errorf("sqlstore: read schema: %w", err)
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:]), nil
}

// normaliseDDL drops identifier quotes and collapses whitespace, with none
// left beside a parenthesis or comma (store's normaliseDDL).
func normaliseDDL(s string) string {
	s = strings.ReplaceAll(s, `"`, "")
	s = strings.Join(strings.Fields(s), " ")
	for _, p := range []string{"(", ")", ","} {
		s = strings.ReplaceAll(s, " "+p, p)
		s = strings.ReplaceAll(s, p+" ", p)
	}
	return s
}
