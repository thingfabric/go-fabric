// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// migrating is the file beside the copies that says that a migration may have begun, and
// which copies there are of the store it is about. [Directory.Opened] removes it.
const migrating = ".migrating"

// underWay is the content of [migrating].
type underWay struct {
	// First is the copy made before the first attempt and Latest the newest, as names of
	// their files: one copy or two.
	First  string `json:"first"`
	Latest string `json:"latest"`
	// State is the store's file as the start left it, as a hash. Another one says that
	// something has written the store since, and not what: the migration, whose steps are
	// transactions of their own and may change rows alone, the former release the user went
	// back to, or a restore. So First stays as the one copy no step of it has touched.
	State string `json:"state"`
}

// readUnderWay reads the file [migrating] at path; there is false for none that can be read.
func readUnderWay(path string) (u underWay, there bool) {
	text, err := os.ReadFile(path) //nolint:gosec // the package's own folder
	if err != nil || json.Unmarshal(text, &u) != nil {
		return underWay{}, false
	}
	return u, true
}

func writeUnderWay(path string, u underWay) error {
	text, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, text)
}

// beforeOpen does what has to be done before the role of the store opens it: the copies
// of one whose factory reset was begun go, and those in clear of one that is sealed; and one
// whose schema the open would migrate is copied.
func (b *beginning) beforeOpen(ctx context.Context, it *item) {
	db, err := b.held[it.Name].Open()
	if err != nil {
		return // the role's own open says what is wrong with the file
	}
	pending, err := storeseam.ResetPending(ctx, db)
	if err == nil && !pending {
		b.dropClear(ctx, db, it)
		b.copyBeforeMigration(ctx, db, it) // closes db
		return
	}
	_ = db.Close()
	if err != nil {
		return // as above
	}
	if err := b.d.forget(it.Name); err != nil {
		// The role must not end the reset before the copies are gone: nothing would
		// tell of them afterwards.
		it.Source, it.Reason, it.Err = None, Refused, err
	} else if it.again { // what was restored is being erased
		it.Source, it.Reason, it.SetAside = Live, Running, false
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
	before, _ := readUnderWay(filepath.Join(folder, migrating))
	if there, _ := exists(filepath.Join(folder, before.First)); !there {
		before = underWay{}
	}
	state, err := b.stateOf(ctx, db, it.Name)
	if err != nil {
		it.CopyErr = fmt.Errorf("backup: copy %s before its migration: %w", it.Name, err)
		return
	}
	now := underWay{First: name + ".db", Latest: name + ".db", State: state}
	if before.First != "" {
		if there, _ := exists(filepath.Join(folder, before.Latest)); there && before.State == state {
			it.Copy = filepath.Join(BeforeMigration, it.Name, before.Latest)
			return
		}
		now.First, now.Latest = before.First, name+".latest.db"
	}
	if err := b.writeCopy(ctx, db, folder, now, it.Name); err != nil {
		it.CopyErr = fmt.Errorf("backup: copy %s before its migration: %w", it.Name, err)
		return
	}
	it.Copy = filepath.Join(BeforeMigration, it.Name, now.Latest)
}

// stateOf is a hash of the store name, which db has open.
func (b *beginning) stateOf(ctx context.Context, db *sql.DB, name string) (string, error) {
	// The log first goes into the file, which then is the whole store.
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return "", err
	}
	_, state, err := hashFile(ctx, b.held[name].Path)
	return state, err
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

// writeCopy writes the latest copy of now into folder, and leaves beside it only the first.
func (b *beginning) writeCopy(ctx context.Context, db *sql.DB, folder string, now underWay, name string) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	if err := leaveRoom(ctx, b.held[name].Path, folder); err != nil {
		return fmt.Errorf("backup: the disk has too little room: %w", err)
	}
	if err := store.Snapshot(ctx, db, filepath.Join(folder, now.Latest)); err != nil {
		return err
	}
	if err := errors.Join(writeUnderWay(filepath.Join(folder, migrating), now), syncFolder(b.dir)); err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	for _, e := range entries {
		if n := e.Name(); n != now.Latest && n != now.First && n != migrating {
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
