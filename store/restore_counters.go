// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"os"
	"strconv"
	"strings"

	"modernc.org/sqlite"

	"thingfabric.dev/go-fabric/internal/storeseam"
)

// risingNumber is a number of a store that must not go back: a peer remembers the
// highest it has seen, or what one of them stood for. A snapshot holds the numbers
// of its moment, and the store it replaces went on from them. So a restored copy
// goes on above both, by step, because the store it replaces may be gone, or may
// itself not be the last that used the numbers.
type risingNumber struct {
	// query reads the numbers by key, from table; update writes one (value, key).
	table, query, update string
	step, limit          uint64
	// wraps: past limit the number starts over, at 1, and the higher of two is the
	// one less than half the range ahead. One that does not wrap stays at limit.
	wraps bool
}

// metadataNumber is the risingNumber of a counter in matter_metadata.
func metadataNumber(key string, step, limit uint64, wraps bool) risingNumber {
	return risingNumber{
		table: "matter_metadata", query: `SELECT key, value FROM matter_metadata WHERE key = '` + key + `'`,
		update: `UPDATE matter_metadata SET value = ? WHERE key = ?`, step: step, limit: limit, wraps: wraps,
	}
}

// risingNumbers are the numbers [Restore] raises. The steps are what a store may
// have used since the snapshot when nothing is left that tells.
var risingNumbers = []risingNumber{
	// An event number a controller has seen makes it skip the event. 2^32 events
	// are more than a year of a hundred a second, and nothing of a 62-bit range.
	metadataNumber(MetadataKeyEventNumber, 1<<32, 1<<62, false),
	// A Check-In counter a client has seen is a replay to it, and one counter under
	// one key must not number two messages. A start takes 1000 of them; 2^20 is a
	// thousand starts. A client renews its key before 2^31 are used, which leaves
	// two thousand restores under one key.
	metadataNumber(metadataKeyICDCounter, 1<<20, math.MaxUint32, true),
	// The same of the group messages sent (groups.GroupDataCounterKey).
	metadataNumber("groupDataCounter", 1<<20, math.MaxUint32, true),
	// A Rotating Device Identifier that comes again tells who saw it before which
	// device it is (the node's count of them); each window advertised takes one.
	metadataNumber("rotating_device_id_lifetime_counter", 1000, 1<<62, false),
	// An endpoint number a controller knows one device by must not become another's
	// (endpoint/sqlitestore's counter). A thousand devices are more than a bridge
	// gains between two backups, and the range takes sixty such steps before the
	// numbering starts over at the free ones.
	{
		table: "matter_endpoint_allocation", query: `SELECT CAST(id AS TEXT), next_endpoint_id FROM matter_endpoint_allocation`,
		update: `UPDATE matter_endpoint_allocation SET next_endpoint_id = ? WHERE id = ?`, step: 1000, limit: math.MaxUint16,
	},
	// A ConfigurationVersion never decreases (the node's settings): the root's, and
	// each bridged endpoint's. One rises with a change of what its endpoint declares.
	{
		table: "matter_settings", query: `SELECT key, CAST(value AS INTEGER) FROM matter_settings
			WHERE key = 'basic_information.configuration_version' OR key LIKE 'bridged\_configuration\_version.%' ESCAPE '\'`,
		update: `UPDATE matter_settings SET value = CAST(? AS TEXT) WHERE key = ?`, step: 1000, limit: math.MaxUint32,
	},
}

// above is the number the restored store goes on with; former counts where the store
// it replaces is known to have held one.
func (n risingNumber) above(snapshot, former uint64, known bool) uint64 {
	base := snapshot
	if n.wraps {
		if known && int32(uint32(former)-uint32(snapshot)) > 0 { //nolint:gosec // the distance on the 32-bit ring
			base = former
		}
		return max((base+n.step)&n.limit, 1)
	}
	return min(max(snapshot, former)+n.step, n.limit)
}

// read returns n's numbers in db, none when it lacks the table.
func (n risingNumber) read(ctx context.Context, db querier) (map[string]uint64, error) {
	var there int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, n.table).Scan(&there); err != nil || there == 0 {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, n.query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	numbers := map[string]uint64{}
	for rows.Next() {
		var key string
		var v int64
		if err := rows.Scan(&key, &v); err != nil {
			return nil, err
		}
		if v > 0 {
			numbers[key] = uint64(v)
		}
	}
	return numbers, rows.Err()
}

// readRising returns the numbers of every one of [risingNumbers] in db.
func readRising(ctx context.Context, db querier) ([]map[string]uint64, error) {
	all := make([]map[string]uint64, len(risingNumbers))
	for i, n := range risingNumbers {
		numbers, err := n.read(ctx, db)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.table, err)
		}
		all[i] = numbers
	}
	return all, nil
}

// raiseNumbers raises the numbers of the snapshot's copy name above its own and,
// where it can be read, those of the store at path that it is to replace.
func raiseNumbers(ctx context.Context, name, path, decision string) error {
	former, sessions, err := formerStore(ctx, path)
	if err != nil {
		// Damaged, which is why a store is restored: the step has to do.
		if ctx.Err() != nil {
			return err
		}
		former, sessions = make([]map[string]uint64, len(risingNumbers)), nil
	}
	db, err := openPlain(name)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := raiseIn(ctx, tx, former, decision); err != nil {
		return err
	}
	if err := dropTimedStates(ctx, tx); err != nil {
		return fmt.Errorf("drop the timed states: %w", err)
	}
	if err := keepSessions(ctx, tx, sessions); err != nil {
		return fmt.Errorf("keep the sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return db.Close()
}

// raiseIn raises the numbers of the database tx is on above its own and former's, and
// leaves [SettingRestored] and decision in it.
func raiseIn(ctx context.Context, tx *sql.Tx, former []map[string]uint64, decision string) error {
	own, err := readRising(ctx, tx)
	if err != nil {
		return err
	}
	for i, n := range risingNumbers {
		for key := range maps.Keys(own[i]) {
			before, known := former[i][key]
			if _, err := tx.ExecContext(ctx, n.update, strconv.FormatUint(n.above(own[i][key], before, known), 10), key); err != nil {
				return fmt.Errorf("raise %s: %w", n.table, err)
			}
		}
	}
	if err := markRestored(ctx, tx, decision); err != nil {
		return fmt.Errorf("mark the restore: %w", err)
	}
	return nil
}

// raiseInPlace raises the numbers of a store that stays where it is as [Restore] raises
// those of a snapshot, once for a decision. Of a database of a newer release, whose
// numbers it may not know, it is [ErrSchemaNewer], with nothing written. What commands
// limited in time stays: the store is the one that ran them, or the latest there is.
func raiseInPlace(ctx context.Context, db *sql.DB, decision string) error {
	if err := checkSchemaStamp(ctx, db); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if done, err := raisedFor(ctx, tx, decision); err != nil || done {
		return err
	}
	if err := raiseIn(ctx, tx, make([]map[string]uint64, len(risingNumbers)), decision); err != nil {
		return err
	}
	return tx.Commit()
}

// querier is what a read needs of a database or of a transaction on it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// raisedFor reports whether the numbers in q were raised for decision.
func raisedFor(ctx context.Context, q querier, decision string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&n); err != nil || n == 0 {
		return false, err
	}
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_settings WHERE key = ? AND value = ?`, settingDecision.Name(), decision).Scan(&n)
	return n != 0, err
}

// restoredFor reports whether the store at path was put there, or raised, for decision.
// It reads a copy, as the store may be one that is yet to be set aside; one that cannot
// be read was not.
func restoredFor(ctx context.Context, path, decision string) (done bool, err error) {
	err = readCopy(ctx, path, func(db *sql.DB) (err error) {
		done, err = raisedFor(ctx, db, decision)
		return err
	})
	if err != nil && ctx.Err() == nil {
		return false, nil
	}
	return done, err
}

// dropTimedStates empties the durations of the states that commands limited in time
// at the moment of the snapshot (the node's nonvolatile.<key>.<cluster>.timed): the
// device's state after the restore is not the one of that command.
func dropTimedStates(ctx context.Context, tx *sql.Tx) error {
	var there int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key LIKE 'nonvolatile.%.timed'`)
	return err
}

// formerSessions is what commands began or allowed in the store that is replaced: the
// node's rows nonvolatile.<endpoint>.<cluster>.session, and the endpoints it has any
// nonvolatile row of.
type formerSessions struct {
	knows map[string]bool
	rows  map[string]string
}

// nonVolatileEndpoint is the endpoint of a row nonvolatile.<endpoint>.<cluster>.<what>,
// whose stable key may have dots of its own.
func nonVolatileEndpoint(row string) string {
	row = strings.TrimPrefix(row, "nonvolatile.")
	for range 2 {
		row = row[:max(strings.LastIndexByte(row, '.'), 0)]
	}
	return row
}

// keepSessions puts the sessions of the store that is replaced in the place of the
// snapshot's, for each endpoint it knows: the device is where the commands since the
// snapshot left it, and one without a session has none any more. Of an endpoint it does
// not know, as in a store made anew before the restore, the snapshot has the last that
// is known, a user's opt-out and charging targets among it. nil, of a store that could
// not be read, leaves all of the snapshot's.
func keepSessions(ctx context.Context, tx *sql.Tx, sessions *formerSessions) error {
	if sessions == nil {
		return nil
	}
	var there int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return err
	}
	ofSnapshot, err := nonVolatileRows(ctx, tx)
	if err != nil {
		return err
	}
	for key := range ofSnapshot {
		if strings.HasSuffix(key, sessionRow) && sessions.knows[nonVolatileEndpoint(key)] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM matter_settings WHERE key = ?`, key); err != nil {
				return err
			}
		}
	}
	for key, value := range sessions.rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO matter_settings (key, value) VALUES (?, ?)`, key, value); err != nil {
			return err
		}
	}
	return nil
}

// sessionRow ends the name of a row with a session.
const sessionRow = ".session"

// readSessions returns what [keepSessions] needs, nil for a store without settings.
func readSessions(ctx context.Context, db *sql.DB) (*formerSessions, error) {
	var there int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return nil, err
	}
	all, err := nonVolatileRows(ctx, db)
	if err != nil {
		return nil, err
	}
	sessions := &formerSessions{knows: map[string]bool{}, rows: map[string]string{}}
	for key, value := range all {
		sessions.knows[nonVolatileEndpoint(key)] = true
		if strings.HasSuffix(key, sessionRow) {
			sessions.rows[key] = value
		}
	}
	return sessions, nil
}

// nonVolatileRows are the rows of the node's nonvolatile values.
func nonVolatileRows(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
},
) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM matter_settings WHERE key LIKE 'nonvolatile.%'`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	values := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, rows.Err()
}

// markRestored writes [SettingRestored] for the counters kept in sealed records, that the
// store is no mere copy ([settingStart]), and decision, when there is one.
func markRestored(ctx context.Context, tx *sql.Tx, decision string) error {
	var there int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&there); err != nil || there == 0 {
		return err
	}
	drawn, err := rand.Int(rand.Reader, big.NewInt(1<<40))
	if err != nil {
		return err
	}
	for key, value := range map[Setting]string{SettingRestored: strconv.FormatInt(drawn.Int64()+1<<20, 10), settingDecision: decision, settingStart: storeseam.MarkRestored + " " + rand.Text()} {
		if value == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO matter_settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
			key.Name(), value); err != nil {
			return err
		}
	}
	return nil
}

// formerStore returns the numbers and sessions of the store at path.
func formerStore(ctx context.Context, path string) (numbers []map[string]uint64, sessions *formerSessions, err error) {
	err = readCopy(ctx, path, func(db *sql.DB) (err error) {
		if numbers, err = readRising(ctx, db); err != nil {
			return err
		}
		sessions, err = readSessions(ctx, db)
		return err
	})
	return numbers, sessions, err
}

// readCopy reads the store at path from a copy of it and its companions: SQLite plays a
// log or a journal into the file it opens, and the store stays as it is until the
// restore is decided.
func readCopy(ctx context.Context, path string, read func(db *sql.DB) error) (err error) {
	tmp, err := createTemp(path)
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		for _, suffix := range append([]string{""}, sqliteCompanions...) {
			_ = os.Remove(name + suffix)
		}
	}()
	if err := errors.Join(copyInto(ctx, tmp, path), tmp.Close()); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		c, err := os.OpenFile(name+suffix, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the temporary file's own companion
		if err != nil {
			return err
		}
		err = copyInto(ctx, c, path+suffix)
		if err = errors.Join(err, c.Close()); errors.Is(err, os.ErrNotExist) {
			err = os.Remove(name + suffix)
		}
		if err != nil {
			return err
		}
	}
	db, err := openPlain(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return read(db)
}

// openPlain opens a file of a restore's own, which nobody else has: without the
// instance lock and the pragmas of a store in use.
func openPlain(name string) (*sql.DB, error) {
	conn, err := sqlite.NewConnector(fileDSN(name, ""))
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(conn), nil
}

// copyInto writes the content of the file at path into dst.
func copyInto(ctx context.Context, dst io.Writer, path string) error {
	src, err := os.Open(path) //nolint:gosec // the caller's own file
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	_, err = io.Copy(dst, readerFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return src.Read(p)
	}))
	return err
}

// temporaryOf reports whether entry is a temporary file of the database named base,
// or a companion SQLite made beside one.
func temporaryOf(entry, base string) bool {
	suffix, ok := strings.CutPrefix(entry, base+tmpInfix)
	for _, c := range sqliteCompanions {
		suffix = strings.TrimSuffix(suffix, c)
	}
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}
