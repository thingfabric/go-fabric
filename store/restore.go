// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"modernc.org/sqlite"
)

// ErrSnapshotUnsound is [Restore]'s refusal of a file it must not put in a
// store's place: one that is no SQLite database, is damaged, holds no table,
// or has a write-ahead log or rollback journal of its own beside it, so that
// the file alone is not the whole database. The store is as it was.
var ErrSnapshotUnsound = errors.New("store: the snapshot is not a sound database")

// SettingFactoryResetPending marks a store whose factory reset began and has not
// erased it yet. The next node on the store finishes the reset before it does
// anything else, so [Restore] takes no snapshot that carries it.
const SettingFactoryResetPending Setting = "node.factory_reset_pending"

// SettingRestored is a number [Restore] draws at random, 2^20 at least, and leaves in
// the file it restored. Whoever keeps a counter Restore cannot read, in a sealed
// record, goes on that far past the number the snapshot holds, once for each
// restore: the CA of a controller does so with its certificates' serial numbers. That
// the number is drawn keeps two restores of one snapshot apart. A number repeats after
// more than 2^20 of them were used since the snapshot, or if two restores draw too
// close together.
const SettingRestored Setting = "store.restored"

// settingDecision names the decision of a start (store/backup) the numbers of the file
// were raised for, written with them in one transaction. A start that was cut short
// finds it and does not raise them again.
const settingDecision Setting = "store.numbers_raised_for"

// ErrSnapshotResetPending is [Restore]'s refusal of a snapshot made while a factory
// reset was under way ([SettingFactoryResetPending]): the next node on the copy
// would erase it. The store is as it was.
var ErrSnapshotResetPending = errors.New("store: the snapshot was made during a factory reset, which the next start would finish on it")

// restorePendingSuffix names, after the database file, the checked copy a
// [Restore] has decided for and not yet put in the file's place. The name
// says so itself: whoever finds it finishes the restore ([finishRestore]).
const restorePendingSuffix = ".restore-pending"

// sqliteCompanions are the suffixes of the files SQLite keeps beside a
// database file: the write-ahead log, its shared-memory index and the
// rollback journal. They belong to one content of the database: beside
// another one SQLite still plays them in, and damages it.
var sqliteCompanions = []string{"-wal", "-shm", "-journal"}

// Restore puts a copy of snapshot, a database [Snapshot] wrote, in the place
// of the SQLite database file at path, for a role that is not running. It is
// the counterpart of Snapshot for both roles: a node and a controller built
// on path afterwards have the state of the moment of the snapshot. path need
// not exist; its directory must.
//
// It does what putting the file there by hand leaves out. The companions of
// the former database (-wal, -shm, -journal), which a process that was
// killed leaves, are removed: SQLite would play them into the restored file
// and damage it. The snapshot is copied, never moved, and stays where it is.
// The copy is checked before the former database is touched (SQLite's
// integrity check): one that fails is [ErrSnapshotUnsound], one a newer
// release wrote [ErrSchemaNewer], one made while a factory reset was under way
// [ErrSnapshotResetPending].
//
// The restored file is the snapshot but for the numbers that must not go back,
// because a peer remembers what the former store did with them: the event numbers,
// the counters of Check-In and group messages, the next endpoint number and the
// ConfigurationVersions. They go on above those of the snapshot and of the former
// store, if it can still be read, by a step of each that is more than a store uses
// between two backups. A counter in a sealed record is raised by its owner, by
// [SettingRestored]. So a device added since the snapshot does not hand its
// endpoint number to another one.
//
// Restore holds the instance lock ([OpenSQLite]) against every other handle
// while it works, those of this process included, and refuses with
// [*LockError] while one is open. Where [LocksInstances] is false it cannot
// see one of another process.
//
// It is all or nothing across a crash or a power cut: the checked and synced
// copy takes a name of its own beside path (".restore-pending") in one
// rename, and from then on the restore is decided. A process that ends before leaves the
// former store, companions included; one that ends after leaves a restore the
// next [OpenSQLite] of path finishes before it opens the file. So does an
// error Restore returns after that point, which says so. A host that opens
// the file with a driver of its own calls Restore again instead.
//
// The restored file is readable and writable by its owner only, as
// OpenSQLite creates it, and the owner is the user Restore runs as. A path
// that names the snapshot itself or one of its companions is
// [ErrSnapshotTarget].
func Restore(ctx context.Context, snapshot, path string) error {
	return restore(ctx, snapshot, path, nil)
}

// errInterrupted ends a restore at a step a test named, as the end of the
// process there would: nothing is cleaned up.
var errInterrupted = errors.New("store: restore: interrupted")

// restoreSteps is told each step of a restore before it runs; an answer of
// true ends the restore there. nil, outside the tests, ends none.
type restoreSteps func(step string) (interrupt bool)

func (s restoreSteps) before(step string) error {
	if s != nil && s(step) {
		return fmt.Errorf("%w before %s", errInterrupted, step)
	}
	return nil
}

func restore(ctx context.Context, snapshot, path string, steps restoreSteps) error {
	key, release, err := acquireLockExclusive(path)
	if err != nil {
		return err
	}
	defer release()
	return restoreHeld(ctx, snapshot, key, "", steps)
}

// restoreHeld is [Restore] of the file key, whose instance lock the caller holds. The
// restored file carries decision ([settingDecision]), when it is set.
func restoreHeld(ctx context.Context, snapshot, key, decision string, steps restoreSteps) error {
	if err := refuseSnapshotOf(snapshot, key); err != nil {
		return err
	}
	removeLeftovers(key)
	name, err := copyChecked(ctx, snapshot, key, decision, steps)
	if err == nil {
		if err = steps.before("decide"); err == nil {
			err = os.Rename(name, key+restorePendingSuffix)
		}
	}
	if err != nil {
		if name != "" && !errors.Is(err, errInterrupted) {
			_ = os.Remove(name)
		}
		return fmt.Errorf("store: restore: %w", err)
	}
	if err := finishRestore(key, steps); err != nil {
		return fmt.Errorf("store: restore: decided, and finished by the next open of the file: %w", err)
	}
	return nil
}

// refuseSnapshotOf refuses a snapshot that is the database at path or one of
// its companions, and one that has companions of its own.
func refuseSnapshotOf(snapshot, path string) error {
	info, err := os.Stat(snapshot)
	if err != nil {
		return fmt.Errorf("store: restore: %w", err)
	}
	for _, suffix := range append([]string{"", restorePendingSuffix}, sqliteCompanions...) {
		if own, err := os.Stat(path + suffix); err == nil && os.SameFile(own, info) {
			return fmt.Errorf("%w: %s", ErrSnapshotTarget, snapshot)
		}
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		if c, err := os.Stat(snapshot + suffix); err == nil && c.Size() > 0 {
			return fmt.Errorf("%w: %s lies beside it: it is a copy of a database in use, not a snapshot", ErrSnapshotUnsound, filepath.Base(snapshot)+suffix)
		}
	}
	return nil
}

// copyChecked copies snapshot into a temporary file of path's, checks it, raises the
// numbers that must not go back ([raiseNumbers]) and syncs it. The name is that of the file as long as it exists.
func copyChecked(ctx context.Context, snapshot, path, decision string, steps restoreSteps) (name string, err error) {
	if err := steps.before("create the copy"); err != nil {
		return "", err
	}
	tmp, err := createTemp(path)
	if err != nil {
		return "", err
	}
	name = tmp.Name()
	if err := steps.before("write the copy"); err != nil {
		_ = tmp.Close()
		return name, err
	}
	if err := errors.Join(copyInto(ctx, tmp, snapshot), tmp.Close()); err != nil {
		return name, err
	}
	if err := steps.before("check the copy"); err != nil {
		return name, err
	}
	if err := checkSound(ctx, name); err != nil {
		return name, err
	}
	if err := steps.before("raise the numbers"); err != nil {
		return name, err
	}
	if err := raiseNumbers(ctx, name, path, decision); err != nil {
		return name, err
	}
	if err := steps.before("sync the copy"); err != nil {
		return name, err
	}
	return name, syncPath(name, os.O_RDWR)
}

type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// checkSound checks the database file name, which nothing writes: it is
// opened immutable, so SQLite creates no companion beside it.
func checkSound(ctx context.Context, name string) error {
	conn, err := sqlite.NewConnector(fileDSN(name, "mode=ro&immutable=1"))
	if err != nil {
		return err
	}
	db := sql.OpenDB(conn)
	defer func() { _ = db.Close() }()
	tables, verdict, err := integrity(ctx, db)
	switch {
	case err != nil:
		return unsound(ctx, err)
	case tables == 0:
		return fmt.Errorf("%w: it is empty", ErrSnapshotUnsound)
	case verdict != "ok":
		return fmt.Errorf("%w: %s", ErrSnapshotUnsound, verdict)
	}
	if err := checkSchemaStamp(ctx, db); err != nil {
		return err
	}
	return refuseBegunReset(ctx, db)
}

// integrity is the number of db's tables and SQLite's verdict on it, "ok" for a
// whole one.
//
// A row that breaks a CHECK, in a table of the host's for one, is no damage of the file,
// and the pragma would name the first of them alone.
func integrity(ctx context.Context, db *sql.DB) (tables int, verdict string, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = 1`); err != nil {
		return 0, "", err
	}
	// Both callers close db with the answer; its one connection goes with it.
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table'`).Scan(&tables); err != nil {
		return 0, "", err
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&verdict); err != nil {
		return 0, "", err
	}
	return tables, strings.TrimSpace(verdict), nil
}

// refuseBegunReset refuses a snapshot marked with [SettingFactoryResetPending].
func refuseBegunReset(ctx context.Context, db *sql.DB) error {
	marked, err := resetPending(ctx, db)
	if err != nil {
		return unsound(ctx, err)
	}
	if marked {
		return ErrSnapshotResetPending
	}
	return nil
}

// resetPending reports whether db is marked with [SettingFactoryResetPending].
func resetPending(ctx context.Context, db *sql.DB) (bool, error) {
	var marked int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'matter_settings'`).Scan(&marked)
	if err == nil && marked != 0 {
		err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM matter_settings WHERE key = ?`, SettingFactoryResetPending.Name()).Scan(&marked)
	}
	return marked != 0, err
}

// fileDSN is the SQLite address of the file name.
func fileDSN(name, query string) string {
	return (&url.URL{Scheme: "file", OmitHost: true, Path: name, RawQuery: query}).String()
}

// unsound is a failed read of a snapshot; the end of ctx is not the
// snapshot's fault.
func unsound(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("%w: %w", ErrSnapshotUnsound, err)
}

// finishRestore puts the copy a [Restore] decided for in the place of the
// database file at path, if there is one; the caller holds the file's
// instance lock. The companions of the former database go first, and the
// directory is synced before the rename as after it: the order has to hold
// on the disk, or a power cut could leave the restored file beside them. It
// starts over from any point it ended at.
func finishRestore(path string, steps restoreSteps) error {
	pending := path + restorePendingSuffix
	if _, err := os.Lstat(pending); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// The name that decides is on the disk before the former store changes.
	if err := steps.before("sync the decision"); err != nil {
		return err
	}
	if err := syncDir(path); err != nil {
		return err
	}
	for _, suffix := range sqliteCompanions {
		if err := steps.before("remove " + suffix); err != nil {
			return err
		}
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := steps.before("sync the removal"); err != nil {
		return err
	}
	if err := syncDir(path); err != nil {
		return err
	}
	if err := steps.before("replace the file"); err != nil {
		return err
	}
	if err := os.Rename(pending, path); err != nil {
		return err
	}
	if err := steps.before("sync the file's place"); err != nil {
		return err
	}
	return syncDir(path)
}

// syncDir syncs the directory of path, so the renames and removals in it
// survive a power cut. Windows does not sync a directory handle; there the
// rename is the step.
func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return syncPath(filepath.Dir(path), os.O_RDONLY)
}
