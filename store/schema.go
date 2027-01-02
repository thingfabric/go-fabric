// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/internal/schemaddl"
	"thingfabric.dev/go-fabric/internal/writetx"
)

// schemaDDL is the DDL this package's queries are written against.
//
// It is embedded rather than kept under testdata/ because a host outside
// this module cannot import a testdata file: before it was embedded, the
// module's own example transcribed 140 lines of it, and two copies of one
// schema drift with nothing to catch it.
//
//go:embed schema.sql
var schemaDDL string

// Schema returns the DDL for the matter_* tables this package reads and
// writes, as one SQL script.
//
// A host that owns a migration tool feeds this text through it — as the
// body of a new migration, or as a fixture its own migration is diffed
// against — and keeps ownership of when it runs. A host without one calls
// [Apply]. Either way the text is the module's, so a column added here
// arrives with the dependency bump instead of being missed.
//
// A host whose migration tool needs the schema as versioned steps rather
// than one idempotent script takes [Migrations] instead; the two produce
// the same schema ([SchemaFingerprint]).
//
// It creates no endpoint table: endpoint identity is keyed on the host's
// own source identity and lives behind endpoint.Store, whose SQLite
// implementation ships its own schema.
func Schema() string { return schemaDDL }

// Apply executes [Schema] against db.
//
// Every statement is idempotent (`IF NOT EXISTS`, `INSERT OR IGNORE`), so
// calling this on every boot is the intended use rather than a first-run
// special case. It does not open a database and does not set pragmas: the
// schema's foreign keys — the refusal of a row that names a fabric the store
// does not hold, and the cascades — need `PRAGMA foreign_keys(1)` on every
// pooled connection. The host sets it in the DSN it opens ([OpenSQLite] does);
// it cannot be fixed up from here. Apply reads the pragma first and refuses a
// handle that has it off with [ErrForeignKeysOff], before it writes anything.
// It reads one pooled connection: a DSN sets the pragma for every connection or
// for none.
//
// A database that has the whole schema is not written: the script runs only
// when a table, an index or a seed row is missing, and each step of [Upgrade]
// looks before it writes. So a service whose state is readable opens it on a
// full or read-only disk.
//
// The DDL runs in one transaction: a statement that fails, or a ctx that
// ends, leaves none of the script applied, and the script costs one commit
// rather than one per statement (issue #749: on a loaded Windows runner
// the per-statement commits outlasted a ten-second start). After the DDL
// it runs [Upgrade], which brings a database created by an earlier release
// of this package in line with the current schema. What that takes out of the
// database is logged on log, nil for [slog.Default].
func Apply(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	if err := requireForeignKeys(ctx, db); err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}
	if err := checkSchemaStamp(ctx, db); err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}
	missing, err := schemaddl.Missing(ctx, db, schemaDDL)
	if err == nil && len(missing) > 0 {
		err = applyScript(ctx, db, schemaDDL)
	}
	if err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}
	return Upgrade(ctx, db, log)
}

// applyScript runs script, a script of one or more statements, in one
// transaction: all of it or none. The script holds no statement SQLite
// refuses inside a transaction (PRAGMA journal_mode, VACUUM).
func applyScript(ctx context.Context, db *sql.DB, script string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, script); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// requireForeignKeys reads PRAGMA foreign_keys on one pooled connection
// and refuses 0 with [ErrForeignKeysOff]: a DSN sets the pragma for every
// connection or for none.
func requireForeignKeys(ctx context.Context, db *sql.DB) error {
	var fk int
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		return fmt.Errorf("read foreign_keys: %w", err)
	}
	if fk == 0 {
		return ErrForeignKeysOff
	}
	return nil
}

// ErrForeignKeysOff is [Apply]'s and [Upgrade]'s refusal of a handle whose connections
// have PRAGMA foreign_keys off — SQLite's default. The host opens its
// database with the pragma on every pooled connection (`_pragma=foreign_keys(1)`
// in a modernc.org/sqlite DSN; [OpenSQLite] sets it).
var ErrForeignKeysOff = errors.New("store: the database handle has PRAGMA foreign_keys off; open it with foreign_keys(1) on every connection")

// Upgrade rewrites the parts of an existing database that an idempotent
// `CREATE TABLE IF NOT EXISTS` cannot reach: a table created by an earlier
// release keeps its old definition, so a changed constraint needs an
// explicit rebuild. Each step detects whether it is due and does nothing
// otherwise, so Upgrade is safe on every boot and on a fresh database.
//
// [Apply] runs it. A host that feeds [Schema] through its own migration
// tool calls it once after that tool has run. Like Apply it refuses a
// handle with PRAGMA foreign_keys off ([ErrForeignKeysOff]) before it
// writes anything.
//
// Steps:
//
//   - matter_group_key_map loses the foreign key from
//     (fabric_index, group_key_set_id) to matter_group_keys. A GroupKeyMap
//     entry may name a key set that does not exist yet — matter.js accepts
//     the write (GroupKeyManagementServer.ts:384-391 at 2fc8945be,
//     #validateGroupKeyMap: the key-set check is commented out, since
//     the specification does not ask for it and tests write the map first)
//     — and the constraint turned that write into a Failure.
//   - matter_fabrics and matter_node_identities gain the columns of
//     migration v8 (the pending mark, the VID verification data, the prior
//     values of an uncommitted UpdateNOC), and matter_server_subscriptions
//     its save order, each one its table lacks, with v8's statements, in
//     one transaction.
//   - The settings matter.fabric.<index>.vid.statement and
//     matter.fabric.<index>.vid.vvsc, where releases before v8 kept a
//     fabric's VID verification data, move into that fabric's
//     vid_statement and vvsc columns and are deleted, in one transaction
//     ([moveVIDSettings]). Once moved there is no key left, so the step
//     finds nothing to do on the next boot.
//   - matter_resumption gains the session-parameter columns of migration
//     v9, each one it lacks, with v9's statements, in one transaction; the
//     schema's CREATE TABLE IF NOT EXISTS creates v9's
//     matter_owed_fabric_events.
//   - The tables that hold a secret gain the seal mark of migration v10,
//     and the DoorLock users and credentials their record source, each
//     column its table lacks, with v10's statements, in one transaction.
//     Upgrade seals nothing under a [Sealer]: [NewSealed] seals the clear rows.
//   - matter_group_key_map gains migration v11's position and
//     matter_resumption its write_seq, with v11's statements; the rows they
//     hold take 0 (the key map reads by GroupID as before, the old
//     resumption records are evicted first).
//   - matter_resumption gains migration v12's initiator, with v12's
//     statement; the records it holds did not record their role and take
//     0, the responder's, so they stay under the per-fabric cap.
//   - matter_group_table gains migration v13's group_name_absent, with
//     v13's statement; the entries it holds were written with their name
//     and take 0.
//   - matter_icd_registrations' icd_key, stored in clear before v0.12.1,
//     is sealed under the store's ICD key ([SettingICDKey]); the schema is
//     unchanged, so the step has no migration of its own. It runs last,
//     after the settings have their seal mark, which it reads with the
//     key.
//   - The boot and operating-hours counters a release before v0.5.0 kept in
//     matter_diagnostics are copied into the settings the node reads them
//     from ([moveDiagnosticsCounters]).
//   - The schema version this release writes is stamped into
//     matter_metadata ([SchemaVersion]). A database stamped with a higher
//     version — written by a newer release — is refused before any step
//     with [ErrSchemaNewer], by Upgrade and by Apply: this release would
//     read it without the newer columns' meaning, and a downgrade is
//     undone by running the newer release or restoring the snapshot taken
//     before the update.
//
// Upgrade adds columns to tables and creates none: a database that lacks a
// table of [Schema] is [ErrSchemaIncomplete], before any step. A host that
// runs [Migrations] with a tool of its own runs Upgrade after all of them, as a
// migration that adds a column Upgrade added before fails on it.
func Upgrade(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	if err := requireForeignKeys(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := checkSchemaStamp(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	tables, err := tableColumns(ctx, db)
	if err != nil {
		return fmt.Errorf("store: upgrade: inspect the tables: %w", err)
	}
	if err := requireTables(tables); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := dropGroupKeyMapKeySetForeignKey(ctx, db, log); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v8"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := moveVIDSettings(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v9"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v10"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v11"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v12"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := addMigrationColumns(ctx, db, tables, "v13"); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := moveDiagnosticsCounters(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	// After v10: the ICD key's setting is read with its seal mark.
	if err := sealClearICDKeys(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	if err := stampSchema(ctx, db); err != nil {
		return fmt.Errorf("store: upgrade: %w", err)
	}
	return nil
}

// SchemaVersion is the schema version this release writes: the number of
// its [Migrations]. [Upgrade] stamps it into the database and refuses a
// database stamped higher ([ErrSchemaNewer]). A release that changes the
// schema adds a migration and moves the version with it
// (TestSchemaVersionCountsTheMigrations).
const SchemaVersion = 13

// ErrSchemaIncomplete is [Upgrade]'s refusal of a database that lacks tables
// of [Schema]; the error names them. Nothing is written. A host that runs
// [Migrations] with a tool of its own ran too few of them, or ran Upgrade
// before them; [Apply] creates the tables itself.
var ErrSchemaIncomplete = errors.New("store: the database lacks tables of the schema")

// requireTables refuses tables that lack one [Schema] creates.
func requireTables(tables map[string]map[string]bool) error {
	wanted, _ := schemaddl.Objects(schemaDDL)
	var missing []string
	for table := range wanted {
		if tables[table] == nil {
			missing = append(missing, table)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("%w: %s", ErrSchemaIncomplete, strings.Join(missing, ", "))
}

// dueCounters selects the settings [moveDiagnosticsCounters] writes, with
// their values: a counter that counted and has no setting yet, no larger than
// its attribute holds (RebootCount is a uint16, TotalOperationalHours a
// uint32). The hours have no place beside the milliseconds the node counts
// since.
const dueCounters = `
SELECT 'gendiag.reboot_count' AS key, CAST(MIN(reboot_count, 65535) AS TEXT) AS value
FROM matter_diagnostics WHERE id = 1 AND reboot_count > 0
    AND NOT EXISTS (SELECT 1 FROM matter_settings WHERE key = 'gendiag.reboot_count')
UNION ALL
SELECT 'gendiag.operational_hours', CAST(MIN(base_operational_hours, 4294967295) AS TEXT)
FROM matter_diagnostics WHERE id = 1 AND base_operational_hours > 0
    AND NOT EXISTS (SELECT 1 FROM matter_settings WHERE key IN ('gendiag.operational_hours', 'gendiag.operational_ms'))`

// moveDiagnosticsCounters copies the counters of matter_diagnostics into the
// settings node keeps them under (node/persist.go, rebootCountSetting and
// legacyOperationalHoursSetting), so that RebootCount and
// TotalOperationalHours go on after the update instead of starting at 0. The
// table keeps its values: once the settings are there nothing is due.
func moveDiagnosticsCounters(ctx context.Context, db *sql.DB) error {
	var due int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+dueCounters+`)`).Scan(&due); err != nil {
		return fmt.Errorf("move the diagnostics counters: %w", err)
	}
	if due == 0 {
		return nil
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO matter_settings (key, value) `+dueCounters); err != nil {
		return fmt.Errorf("move the diagnostics counters: %w", err)
	}
	return nil
}

// metadataKeySchemaVersion is the matter_metadata key of the stamp.
const metadataKeySchemaVersion = "store.schema_version"

// ErrSchemaNewer is [Apply]'s and [Upgrade]'s refusal of a database a
// newer release wrote: its schema version stamp is higher than
// [SchemaVersion]. Nothing is written.
var ErrSchemaNewer = errors.New("store: the database was written by a newer release")

// checkSchemaStamp refuses a database stamped with a version above
// [SchemaVersion]. A database without matter_metadata, or without the
// stamp (a new one, or one an earlier release wrote), passes.
func checkSchemaStamp(ctx context.Context, db *sql.DB) error {
	stamped, err := schemaStamp(ctx, db)
	if err != nil {
		return err
	}
	if stamped > SchemaVersion {
		return fmt.Errorf("%w: schema version %d, this release writes %d", ErrSchemaNewer, stamped, SchemaVersion)
	}
	return nil
}

// schemaStamp is the version the database is stamped with, 0 for none.
func schemaStamp(ctx context.Context, db *sql.DB) (stamped int64, err error) {
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'matter_metadata'`).Scan(&tables); err != nil {
		return 0, fmt.Errorf("read the schema version: %w", err)
	}
	if tables == 0 {
		return 0, nil
	}
	err = db.QueryRowContext(ctx, `SELECT value FROM matter_metadata WHERE key = ?`, metadataKeySchemaVersion).Scan(&stamped)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read the schema version: %w", err)
	}
	return stamped, nil
}

// stampSchema writes [SchemaVersion] as the database's stamp, unless it is
// there.
func stampSchema(ctx context.Context, db *sql.DB) error {
	var stamped bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM matter_metadata WHERE key = ? AND value = ?)`, metadataKeySchemaVersion, SchemaVersion).Scan(&stamped); err != nil {
		return fmt.Errorf("read the schema version: %w", err)
	}
	if stamped {
		return nil
	}
	if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO matter_metadata (key, value) VALUES (?, ?)`, metadataKeySchemaVersion, SchemaVersion); err != nil {
		return fmt.Errorf("stamp the schema version: %w", err)
	}
	return nil
}

// addMigrationColumns adds each column the migration version adds (v8:
// the fabric pending mark, the VID verification data and the prior
// values; v9: the resumption record's session parameters) that its table
// does not have yet, with the migration's own statement, so the table text
// is the one [Migrations] produces. It decides per column: a database from an
// earlier release may lack one of the two tables, which the schema's
// CREATE TABLE IF NOT EXISTS then creates with the columns already in it.
// The statements run in one transaction, so a failure adds none of them;
// a table that does not exist is left alone. tables are the tables before any
// version ran: no version adds a column another one names. When it lacks a
// column the tables are read again under the write lock: another process that
// upgrades the same file may have added it meanwhile.
func addMigrationColumns(ctx context.Context, db *sql.DB, tables map[string]map[string]bool, version string) error {
	if len(missingColumns(tables, version)) == 0 {
		return nil
	}
	if err := writetx.Run(ctx, db, func(conn *sql.Conn) error {
		tables, err := tableColumns(ctx, conn)
		if err != nil {
			return err
		}
		for _, stmt := range missingColumns(tables, version) {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("add the %s columns: %w", version, err)
	}
	return nil
}

// missingColumns is the migration version's ADD COLUMN statements whose column
// the table in tables lacks.
func missingColumns(tables map[string]map[string]bool, version string) (due []string) {
	for _, m := range addColumnRE.FindAllStringSubmatch(mustMigrationFile(version+".up.sql"), -1) {
		if columns := tables[m[2]]; columns != nil && !columns[m[3]] {
			due = append(due, m[1])
		}
	}
	return due
}

// rowsQuerier is a database, one of its connections or a transaction.
type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// tableColumns is the database's tables, each with the names of its columns.
func tableColumns(ctx context.Context, q rowsQuerier) (map[string]map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.name, c.name FROM sqlite_master AS m JOIN pragma_table_info(m.name) AS c WHERE m.type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tables := map[string]map[string]bool{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return nil, err
		}
		if tables[table] == nil {
			tables[table] = map[string]bool{}
		}
		tables[table][column] = true
	}
	return tables, rows.Err()
}

// deleteOrphans deletes the rows whose fabric is gone from each of the
// [fabricOwnedTables] and [fabricKeyedTables] conn's database has: a handle
// without foreign keys removed the fabric and left them. A new fabric that gets
// the index would find another's keys and access control entries under it.
func deleteOrphans(ctx context.Context, conn *sql.Conn, log *slog.Logger) error {
	tables, err := tableColumns(ctx, conn)
	if err != nil {
		return err
	}
	if log == nil {
		log = slog.Default()
	}
	for _, table := range slices.Concat(fabricOwnedTables, fabricKeyedTables) {
		if tables[table] == nil {
			continue
		}
		res, err := conn.ExecContext(ctx, `DELETE FROM `+table+` WHERE fabric_index NOT IN (SELECT fabric_index FROM matter_fabrics)`) //nolint:gosec // the package's constants
		if err != nil {
			return fmt.Errorf("delete the rows without a fabric: %s: %w", table, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n > 0 {
			log.WarnContext(ctx, "matter.store.orphans.deleted", slog.String("table", table), slog.Int64("count", n),
				slog.String("detail", "rows of a fabric the database no longer holds"))
		}
	}
	return nil
}

// addColumnRE matches one ALTER TABLE … ADD COLUMN statement of a
// migration: the statement, its table and its column.
var addColumnRE = regexp.MustCompile(`(?m)^(ALTER TABLE (\w+) ADD COLUMN (\w+) [^;]*);`)

// vidSettingFields are the two settings a release before v8 kept a
// fabric's VID verification data under, "matter.fabric.<index>.vid.<field>",
// with the column each one moves into.
var vidSettingFields = map[string]string{"statement": "vid_statement", "vvsc": "vvsc"}

// vidSettingKey is the key cluster/core's vidSettingKey builds
// (cluster/core/vid_verification.go:65-67): the fabric index in decimal.
func vidSettingKey(fabricIndex int, field string) string {
	return "matter.fabric." + strconv.Itoa(fabricIndex) + ".vid." + field
}

// moveVIDSettings moves every VID setting into its fabric's column and
// deletes the key, in one transaction. The value is decoded as
// cluster/core's vidVerification decodes it
// (cluster/core/vid_verification.go:74-78): hex, a decoding error ignored
// with what decoded before it kept, an empty value meaning none; the column
// takes NULL for none. A key present wins over the column, since only a
// release before v8 writes the key and so it is the later write. A key
// whose fabric the table does not hold (a removed fabric's emptied value)
// is deleted without a move. Keys of another shape are not the caller's
// and stay.
func moveVIDSettings(ctx context.Context, db *sql.DB) error {
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('matter_fabrics') WHERE name = 'vid_statement'`).Scan(&columns); err != nil {
		return fmt.Errorf("move the VID settings: %w", err)
	}
	if columns == 0 {
		return nil // no matter_fabrics: nothing to move into
	}
	if due, err := readVIDSettings(ctx, db); err != nil || len(due) == 0 {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move the VID settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	moved, err := readVIDSettings(ctx, tx)
	if err != nil || len(moved) == 0 {
		return err
	}
	for _, m := range moved {
		var value any
		if b, _ := hex.DecodeString(m.value); len(b) > 0 {
			value = b
		}
		if _, err := tx.ExecContext(ctx, `UPDATE matter_fabrics SET `+vidSettingFields[m.field]+` = ? WHERE fabric_index = ?`, value, m.fabricIndex); err != nil { //nolint:gosec // the column is one of vidSettingFields' constants
			return fmt.Errorf("move the VID setting %q: %w", m.key, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key = ?`, m.key); err != nil {
			return fmt.Errorf("move the VID setting %q: %w", m.key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("move the VID settings: %w", err)
	}
	return nil
}

type vidSetting struct {
	key, value, field string
	fabricIndex       int
}

// readVIDSettings returns the settings whose key is exactly one
// [vidSettingKey] builds for a fabric index 0..255 (the uint8 the caller
// formats).
func readVIDSettings(ctx context.Context, q rowsQuerier) ([]vidSetting, error) {
	keys := make(map[string]vidSetting, 2*256)
	for i := range 256 {
		for field := range vidSettingFields {
			k := vidSettingKey(i, field)
			keys[k] = vidSetting{key: k, field: field, fabricIndex: i}
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM matter_settings WHERE key LIKE 'matter.fabric.%.vid.%'`)
	if err != nil {
		return nil, fmt.Errorf("move the VID settings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []vidSetting
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("move the VID settings: %w", err)
		}
		if m, ok := keys[k]; ok {
			m.value = v
			out = append(out, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("move the VID settings: %w", err)
	}
	return out, nil
}

// dropGroupKeyMapKeySetForeignKey rebuilds matter_group_key_map without its
// foreign key to matter_group_keys when the table still carries one. SQLite
// cannot drop a constraint in place: the rows move to a new table of the
// current definition, which then takes the old name — all in one
// transaction; the statements are migration v3's ([Migrations]). Nothing
// references matter_group_key_map, so the rebuild needs no foreign_keys
// pragma change.
func dropGroupKeyMapKeySetForeignKey(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	due, err := groupKeyMapHasKeySetForeignKey(ctx, db)
	if err != nil || !due {
		return err
	}
	return rebuildGroupKeyMap(ctx, db, log)
}

// rebuildGroupKeyMap runs v3's rebuild unless the table lost its foreign key
// meanwhile: the rebuild copies v3's columns only, so a second one would drop
// what later versions added to the table. Before it, in the same transaction,
// the rows without a fabric go ([deleteOrphans]): the rebuilt table's foreign
// key would refuse them, and with them every later open.
func rebuildGroupKeyMap(ctx context.Context, db *sql.DB, log *slog.Logger) error {
	if err := writetx.Run(ctx, db, func(conn *sql.Conn) error {
		due, err := groupKeyMapHasKeySetForeignKey(ctx, conn)
		if err != nil || !due {
			return err
		}
		if err := deleteOrphans(ctx, conn, log); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, mustMigrationFile("v3.up.sql"))
		return err
	}); err != nil {
		return fmt.Errorf("rebuild matter_group_key_map: %w", err)
	}
	return nil
}

// groupKeyMapHasKeySetForeignKey reports whether matter_group_key_map still
// has the foreign key into matter_group_keys.
func groupKeyMapHasKeySetForeignKey(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
},
) (bool, error) {
	var n int
	if err := q.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM pragma_foreign_key_list('matter_group_key_map') WHERE "table" = 'matter_group_keys'`,
	).Scan(&n); err != nil {
		return false, fmt.Errorf("inspect matter_group_key_map: %w", err)
	}
	return n > 0, nil
}
