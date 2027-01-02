// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// migrating is the file beside the copies that says that a migration may have begun and
// for which state of the store they were made. [Directory.Opened] removes it.
const migrating = ".migrating"

// underWay is the content of [migrating].
type underWay struct {
	// First is the copy made before the first attempt, as the name of its file, and Shape
	// the tables and columns the store had then, as a hash. A store that still has them
	// is one the migration has not touched.
	First string `json:"first"`
	Shape string `json:"shape"`
	// State is the store's file as the start left it, as a hash. Another one says that
	// something has written the store since: the migration, or the former release the user
	// went back to.
	State string `json:"state"`
}

// beforeOpen does what has to be done before the role of the store opens it: the copies
// of one whose factory reset was begun go, and one whose schema the open would migrate is
// copied.
func (b *beginning) beforeOpen(ctx context.Context, d *Directory, it *item) {
	db, err := b.held[it.Name].Open()
	if err != nil {
		return // the role's own open says what is wrong with the file
	}
	pending, err := storeseam.ResetPending(ctx, db)
	if err == nil && !pending {
		b.copyBeforeMigration(ctx, db, it) // closes db
		return
	}
	_ = db.Close()
	if err != nil {
		return // as above
	}
	if err := d.forget(it.Name); err != nil {
		// The role must not end the reset before the copies are gone: nothing would
		// tell of them afterwards.
		it.Source, it.Reason, it.Err = None, Refused, err
	}
}

// copyBeforeMigration copies the store of it, which db has open, when the open of a role
// would migrate its schema, and closes db.
func (b *beginning) copyBeforeMigration(ctx context.Context, db *sql.DB, it *item) {
	defer func() { _ = db.Close() }()
	name, due, err := schemaOf(ctx, db)
	if err != nil {
		return // the role's own open says what is wrong with the file
	}
	folder := filepath.Join(b.dir, BeforeMigration, it.Name)
	if !due {
		_ = removeFile(filepath.Join(folder, migrating))
		return
	}
	var before underWay
	if text, err := os.ReadFile(filepath.Join(folder, migrating)); err == nil && //nolint:gosec // the package's own folder
		json.Unmarshal(text, &before) == nil && it.from == "" {
		if there, _ := exists(filepath.Join(folder, before.First)); !there {
			before = underWay{}
		}
	}
	now, err := b.underWayNow(ctx, db, it.Name)
	if err != nil {
		it.CopyErr = fmt.Errorf("backup: copy %s before its migration: %w", it.Name, err)
		return
	}
	// A migration that was cut short leaves tables of both schemas. What has written
	// the store since cannot be told, so the copy of before stays beside the new one.
	halfThrough := before.First != "" && before.Shape != now.Shape
	now.First = name + ".db"
	copied := now.First
	if halfThrough {
		copied = name + ".begun.db"
		now.First, now.Shape = before.First, before.Shape
	}
	path := filepath.Join(BeforeMigration, it.Name, copied)
	if there, _ := exists(b.path(path)); before.State == now.State && there {
		it.Copy = path
		return
	}
	if err := b.writeCopy(ctx, db, folder, copied, now, it.Name); err != nil {
		it.CopyErr = fmt.Errorf("backup: copy %s before its migration: %w", it.Name, err)
		return
	}
	it.Copy = path
}

// underWayNow is the shape and state of the store name, which db has open.
func (b *beginning) underWayNow(ctx context.Context, db *sql.DB, name string) (now underWay, err error) {
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(sql, name) FROM sqlite_schema ORDER BY type, name`)
	if err != nil {
		return now, err
	}
	defer func() { _ = rows.Close() }()
	shape := sha256.New()
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return now, err
		}
		_, _ = io.WriteString(shape, ddl+"\x00")
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return now, err
	}
	// The log first goes into the file, which then is the whole store.
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return now, err
	}
	_, now.State, err = hashFile(ctx, b.held[name].Path)
	now.Shape = hex.EncodeToString(shape.Sum(nil))
	return now, err
}

// schemaOf names the schemas db holds with their versions, and says whether the open of
// a role would migrate one.
func schemaOf(ctx context.Context, db *sql.DB) (name string, due bool, err error) {
	var parts []string
	for _, s := range storeseam.Schemas {
		there, version, outdated, err := s.State(ctx, db)
		if err != nil {
			return "", false, err
		}
		if !there {
			continue
		}
		part := s.Name + "-unstamped" // of a release before the stamp
		if version > 0 {
			part = fmt.Sprintf("%s-v%d", s.Name, version)
		}
		parts, due = append(parts, part), due || outdated
	}
	return strings.Join(parts, "."), due, nil
}

// writeCopy writes the copy to the file copied in folder, and leaves beside it only the
// first of the migration that is under way.
func (b *beginning) writeCopy(ctx context.Context, db *sql.DB, folder, copied string, now underWay, name string) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	if err := leaveRoom(ctx, b.held[name].Path, folder); err != nil {
		return fmt.Errorf("backup: the disk has too little room: %w", err)
	}
	if err := store.Snapshot(ctx, db, filepath.Join(folder, copied)); err != nil {
		return err
	}
	text, err := json.Marshal(now)
	if err != nil {
		return err
	}
	if err := errors.Join(atomicfile.WriteFile(filepath.Join(folder, migrating), text), syncFolder(b.dir)); err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	for _, e := range entries {
		if n := e.Name(); n != copied && n != now.First && n != migrating {
			_ = os.RemoveAll(filepath.Join(folder, n))
		}
	}
	return err
}

// leaveRoom makes sure that the disk has room for the store at path twice: once for its
// copy, and once for the migration, which a copy that took the last blocks would keep
// from ending. It writes as much, in a file that goes again, and nothing a file system
// could compress.
func leaveRoom(ctx context.Context, path, folder string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	name := filepath.Join(folder, "room")
	f, err := os.Create(name) //nolint:gosec // the package's own folder
	if err != nil {
		return err
	}
	defer func() { _ = errors.Join(f.Close(), os.Remove(name)) }()
	block := make([]byte, 1<<16)
	for left := 2 * info.Size(); left > 0; left -= int64(len(block)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, _ = rand.Read(block)
		if _, err := f.Write(block[:min(left, int64(len(block)))]); err != nil {
			return err
		}
	}
	return f.Sync()
}
