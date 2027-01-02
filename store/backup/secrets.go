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

// dropClear removes those of copies that hold a secret in clear which a store that holds
// what now says has sealed or no more, and names them. A copy nobody can read counts as
// one in clear.
func dropClear(ctx context.Context, dir string, now []storeseam.SecretState, copies []string) (dropped []string, err error) {
	var errs []error
	for _, path := range copies {
		clearThere, err := inClear(ctx, filepath.Join(dir, path), now)
		if ctx.Err() != nil {
			return dropped, errors.Join(append(errs, ctx.Err())...)
		}
		if !clearThere && err == nil {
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

// inClear reports whether the copy of a store at path holds a secret in clear which the
// store has sealed or no more, by what it holds now. An err is a copy that cannot be read,
// where that matters.
func inClear(ctx context.Context, path string, now []storeseam.SecretState) (bool, error) {
	for i, state := range now {
		if state < storeseam.SecretScrubOwed {
			continue
		}
		var then storeseam.SecretState
		if err := storeseam.Look(ctx, path, func(db *sql.DB) (err error) {
			then, err = storeseam.Secrets[i].State(ctx, db)
			return err
		}); err != nil {
			return false, err
		}
		if then == storeseam.SecretClear || then == storeseam.SecretScrubOwed {
			return true, nil
		}
	}
	return false, nil
}

// dropClear is the dropping of a start that has the store of it open as db. A damaged file
// that this process set aside stays, for what was written last is in it alone: the decision
// says that it may hold secrets in clear, and the next process drops it.
func (b *beginning) dropClear(ctx context.Context, db *sql.DB, it *item) {
	now, err := secretsOf(ctx, db)
	if err != nil {
		it.DropErr = fmt.Errorf("backup: judge whether the store is sealed: %w", err)
		return
	}
	b.d.safe[it.Name] = now
	aside := filepath.Join(SetAside, it.Name, it.Name)
	copies := copiesOf(b.dir, it.Name, it.former)
	if it.SetAside && (it.Reason == RestoredOverDamaged || it.Reason == RestoredFormerOverDamaged || it.Reason == RestoredOlder) {
		b.d.kept[it.Name] = true
	}
	if b.d.kept[it.Name] && slices.Contains(copies, aside) {
		copies = without(copies, aside)
		clearThere, err := inClear(ctx, filepath.Join(b.dir, aside), now)
		it.AsideInClear = clearThere || err != nil
	}
	it.Dropped, it.DropErr = dropClear(ctx, b.dir, now, copies)
	if slices.Contains(it.Dropped, aside) {
		it.SetAside = false
	}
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
		_ = os.Remove(filepath.Join(dir, folder, asideID))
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
		// restores from it. An older copy stays until a backup has a new one. One that was
		// made of the store before it was sealed goes with its snapshot, which an archiver
		// may be reading, and is not carried into another ([state.safe]).
		if e, _ := s.manifest.entry(name); s.err != nil || e.older() {
			if there, err := holdsSomething(filepath.Join(s.dir, name)); err == nil && there {
				copies = append(copies, inSnapshot)
			}
		}
	}
	if d.kept[name] {
		copies = without(copies, filepath.Join(SetAside, name, name))
	}
	live := filepath.Join(d.dir, name)
	if there, err := storeseam.FileExists(live); err != nil || !there {
		return nil, err
	}
	db, err := store.OpenSQLite(live)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	now, err := secretsOf(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("backup: judge whether the store is sealed: %w", err)
	}
	d.safe[name] = now
	dropped, err = dropClear(ctx, d.dir, now, copies)
	if s != nil && s.err == nil && slices.Contains(dropped, inSnapshot) {
		id, dropErr := s.drop(d.mayBeLast(), func(e manifestEntry) bool { return e.Name == name })
		d.renamed(s.id, id)
		err = errors.Join(err, dropErr)
	}
	return dropped, err
}
