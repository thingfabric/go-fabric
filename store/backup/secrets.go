// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/internal/storeseam"
	"thingfabric.dev/go-fabric/store"
)

// copiesOf are the files with a copy of the store name that [Begin] and the role's start
// leave, as paths in dir.
func copiesOf(dir, name, former string) (copies []string) {
	add := func(path string) {
		if info, err := os.Stat(filepath.Join(dir, path)); err == nil && info.Mode().IsRegular() {
			copies = append(copies, path)
		}
	}
	for _, aside := range []string{SetAside, asideNew} {
		add(filepath.Join(aside, name, name))
	}
	folder := filepath.Join(BeforeMigration, name)
	entries, _ := os.ReadDir(filepath.Join(dir, folder))
	for _, e := range entries { // with what a copy that was cut short left
		companion := strings.HasSuffix(e.Name(), "-wal") || strings.HasSuffix(e.Name(), "-shm") || strings.HasSuffix(e.Name(), "-journal")
		if e.Name() != migrating && !companion {
			add(filepath.Join(folder, e.Name()))
		}
	}
	if former != "" {
		add(former)
	}
	return copies
}

// dropClear removes those of copies that hold a secret in clear which the store live has
// sealed or no more, and names them. Both sides are judged by what the databases say. A
// copy nobody can read counts as one in clear.
func dropClear(ctx context.Context, dir string, live *sql.DB, copies []string) (dropped []string, err error) {
	if len(copies) == 0 {
		return nil, nil
	}
	now, err := secretsOf(ctx, live)
	if err != nil {
		return nil, fmt.Errorf("backup: judge whether the store is sealed: %w", err)
	}
	var errs []error
	for _, path := range copies {
		clearThere := false
		for i, state := range now {
			if state < storeseam.SecretScrubOwed {
				continue
			}
			then := storeseam.SecretClear
			if err := storeseam.Look(ctx, filepath.Join(dir, path), func(db *sql.DB) (err error) {
				then, err = storeseam.Secrets[i].State(ctx, db)
				return err
			}); err != nil {
				then = storeseam.SecretClear
			}
			if ctx.Err() != nil {
				return dropped, errors.Join(append(errs, ctx.Err())...)
			}
			clearThere = clearThere || then == storeseam.SecretClear || then == storeseam.SecretScrubOwed
		}
		if !clearThere {
			continue
		}
		if err := dropCopy(dir, path); err != nil {
			errs = append(errs, fmt.Errorf("backup: remove the copy %s, which holds secrets in clear: %w", path, err))
			continue
		}
		dropped = append(dropped, path)
	}
	return dropped, errors.Join(errs...)
}

// secretsOf judges db by each of [storeseam.Secrets], in their order.
func secretsOf(ctx context.Context, db *sql.DB) ([]storeseam.SecretState, error) {
	states := make([]storeseam.SecretState, len(storeseam.Secrets))
	for i, s := range storeseam.Secrets {
		var err error
		if states[i], err = s.State(ctx, db); err != nil {
			return nil, err
		}
	}
	return states, nil
}

// dropCopy removes the copy at path in dir with its companions, those first: without the
// file they say nothing any more, and the file alone is looked at again.
func dropCopy(dir, path string) error {
	file := filepath.Join(dir, path)
	var errs []error
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Remove(file + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(append(errs, syncFolder(filepath.Dir(file)))...); err != nil {
		return err
	}
	if folder := filepath.Dir(path); folder != "." {
		_ = os.Remove(filepath.Join(dir, folder)) // when it was the last
	}
	return nil
}

// dropClearOpened is dropClear for a store its role has open.
func (d *Directory) dropClearOpened(ctx context.Context, name string) (dropped []string, err error) {
	copies := copiesOf(d.dir, name, "")
	inSnapshot := filepath.Join(Dir, name)
	s, err := readSnapshot(d.dir)
	if err != nil {
		return nil, err
	}
	if s != nil {
		// One whose manifest cannot be read goes when every store has opened, and nobody
		// restores from it. An older copy stays until a backup has a new one.
		if e, _ := s.manifest.entry(name); s.err != nil || e.older() {
			if there, err := holdsSomething(filepath.Join(s.dir, name)); err == nil && there {
				copies = append(copies, inSnapshot)
			}
		}
	}
	live := filepath.Join(d.dir, name)
	if there, err := storeseam.FileExists(live); err != nil || !there || len(copies) == 0 {
		return nil, err
	}
	db, err := store.OpenSQLite(live)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	dropped, err = dropClear(ctx, d.dir, db, copies)
	if s != nil && s.err == nil && slices.Contains(dropped, inSnapshot) {
		id, dropErr := s.drop(d.refused, func(e manifestEntry) bool { return e.Name == name })
		if d.left && d.found == s.id {
			d.found, d.left = id, id != ""
		}
		err = errors.Join(err, dropErr)
	}
	return dropped, err
}
