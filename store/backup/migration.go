// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// migrating is the file beside a copy that says that the migration it was made for may
// have begun. [Directory.Opened] removes it. While it is there, the store may be half
// through, and the copy is the one of before.
const migrating = ".migrating"

// copyBeforeMigration copies the store of it, which is not open, when the open of a role
// would migrate its schema.
func (b *beginning) copyBeforeMigration(ctx context.Context, it *item) {
	if it.Err != nil || it.Source == None {
		return
	}
	db, err := b.held[it.Name].Open()
	if err != nil {
		return // the role's own open says what is wrong with the file
	}
	defer func() { _ = db.Close() }()
	name, due, err := schemaOf(ctx, db)
	if err != nil {
		return // as above
	}
	folder := filepath.Join(b.dir, BeforeMigration, it.Name)
	if !due {
		_ = removeFile(filepath.Join(folder, migrating))
		return
	}
	copied := filepath.Join(BeforeMigration, it.Name, name+".db")
	if it.from == "" {
		if begun, _ := exists(filepath.Join(folder, migrating)); begun {
			if there, _ := exists(b.path(copied)); there {
				it.Copy = copied
				return
			}
		}
	}
	if err := b.writeCopy(ctx, db, folder, b.path(copied), it.Name); err != nil {
		it.CopyErr = fmt.Errorf("backup: copy %s before its migration: %w", it.Name, err)
		return
	}
	it.Copy = copied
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

// writeCopy writes the copy to path, the one file of folder when it is through.
func (b *beginning) writeCopy(ctx context.Context, db *sql.DB, folder, path, name string) error {
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	if err := leaveRoom(ctx, b.held[name].Path, folder); err != nil {
		return fmt.Errorf("the disk has too little room: %w", err)
	}
	if err := store.Snapshot(ctx, db, path); err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(path) {
			_ = os.RemoveAll(filepath.Join(folder, e.Name()))
		}
	}
	return errors.Join(atomicfile.WriteFile(filepath.Join(folder, migrating), []byte("the migration may have begun\n")), syncFolder(b.dir))
}

// leaveRoom makes sure that the disk has room for the store at path twice: once for its
// copy, and once for the migration, which a copy that took the last blocks would keep
// from ending. It writes as much, in a file that goes again.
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
		if _, err := f.Write(block[:min(left, int64(len(block)))]); err != nil {
			return err
		}
	}
	return f.Sync()
}
