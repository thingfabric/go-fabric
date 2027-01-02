// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"thingfabric.dev/go-fabric/internal/atomicfile"
)

const (
	// asideID is the file in [asideNew], and then in [SetAside], that names the snapshot
	// whose restore sets the files aside.
	asideID = ".snapshot-id"
	// asidePart begins the name of a folder in [asideNew] that is not complete.
	asidePart = ".part-"
)

// asideID is the content of the file [asideID] for what it replaces.
func (b *beginning) asideID(it *item) string {
	if b.snap != nil {
		return b.snap.id
	}
	return it.former
}

// isAside reports whether the file name that lay there before the restore id is kept.
func (b *beginning) isAside(name, id string) bool {
	for _, folder := range []string{asideNew, SetAside} {
		by, err := os.ReadFile(filepath.Join(b.path(folder), asideID)) //nolint:gosec // the package's own folder
		if err != nil || string(by) != id {
			continue
		}
		if there, err := exists(filepath.Join(b.path(folder), name)); err == nil && there {
			return true
		}
	}
	return false
}

// setAside keeps the live file of it, which is at path, in [asideNew]. The file stays at
// its path: [store.Restore] reads the numbers out of the store it replaces. One that a
// start of the same restore set aside before it was cut short stays as it is, for the
// live file may be the restored one by now.
func (b *beginning) setAside(ctx context.Context, it *item, path string) error {
	if there, err := holdsSomething(path); err != nil || !there {
		return err
	}
	if err := b.steps.before("set aside " + it.Name); err != nil {
		return err
	}
	id := b.asideID(it)
	folder := b.path(asideNew)
	if by, err := os.ReadFile(filepath.Join(folder, asideID)); err != nil || string(by) != id { //nolint:gosec // the package's own folder
		// Of another restore: what it replaced is kept before this one begins.
		b.keepAside(nil)
		if err := errors.Join(os.RemoveAll(folder), os.Mkdir(folder, 0o700)); err != nil {
			return err
		}
		if err := errors.Join(atomicfile.WriteFile(filepath.Join(folder, asideID), []byte(id)), syncFolder(b.dir)); err != nil {
			return err
		}
	}
	if done, err := exists(filepath.Join(folder, it.Name)); err != nil || done {
		it.SetAside = done
		return err
	}
	part := filepath.Join(folder, asidePart+it.Name)
	if err := errors.Join(os.RemoveAll(part), os.Mkdir(part, 0o700)); err != nil {
		return err
	}
	suffixes := []string{""}
	if it.Store { // the index "-shm" is made anew from the log
		suffixes = append(suffixes, "-wal", "-journal")
	}
	for _, suffix := range suffixes {
		if err := linkOrCopy(ctx, path+suffix, filepath.Join(part, it.Name+suffix)); err != nil && (suffix == "" || !errors.Is(err, fs.ErrNotExist)) {
			return err
		}
	}
	if err := syncFolder(part); err != nil {
		return err
	}
	if err := b.steps.before("keep " + it.Name + " set aside"); err != nil {
		return err
	}
	if err := os.Rename(part, filepath.Join(folder, it.Name)); err != nil {
		return err
	}
	it.SetAside = true
	return syncFolder(folder)
}

// keepAside gives what was set aside the name [SetAside], in the place of what an
// earlier restore left there, once the restore is through. A file that is still the live
// one was not replaced, in a start that was cut short and whose snapshot is gone: it is
// no copy, and goes. What fails here is made up for by the next start.
func (b *beginning) keepAside(items []*item) {
	folder := b.path(asideNew)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	kept := 0
	for _, e := range entries {
		name := e.Name()
		if name == asideID { // stays, for [beginning.isAside]
			continue
		}
		if strings.HasPrefix(name, asidePart) || sameFile(filepath.Join(folder, name, name), b.path(name)) {
			_ = os.RemoveAll(filepath.Join(folder, name))
			continue
		}
		kept++
	}
	if kept == 0 {
		_ = os.RemoveAll(folder)
		return
	}
	if replaceFolder(b.dir, asideNew, SetAside, asideOld) != nil {
		return
	}
	for _, it := range items {
		if it.SetAside {
			if there, err := exists(filepath.Join(b.path(SetAside), it.Name)); err != nil || !there {
				it.SetAside = false
			}
		}
	}
}

func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}
