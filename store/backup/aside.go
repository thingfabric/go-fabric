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
	// asideID is the file beside what was set aside of a store or file, in a folder of its
	// own in [asideNew] and then in [SetAside]. It names the snapshot whose restore did it.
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

// asideOf is the folder of what was set aside of name, in [asideNew] or [SetAside].
func (b *beginning) asideOf(folder, name string) string { return filepath.Join(b.path(folder), name) }

// isAside reports whether the file name that lay there before the restore id is kept.
func (b *beginning) isAside(name, id string) bool {
	return b.isAsideIn(asideNew, name, id) || b.isAsideIn(SetAside, name, id)
}

func (b *beginning) isAsideIn(folder, name, id string) bool {
	by, err := os.ReadFile(filepath.Join(b.asideOf(folder, name), asideID)) //nolint:gosec // the package's own folder
	if err != nil || string(by) != id {
		return false
	}
	there, err := exists(filepath.Join(b.asideOf(folder, name), name))
	return err == nil && there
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
	if b.isAsideIn(asideNew, it.Name, id) {
		it.SetAside = true
		return nil
	}
	// What another restore replaced is kept before this one begins.
	if err := b.keep(ctx, it.Name); err != nil {
		return err
	}
	folder := b.path(asideNew)
	if err := os.Mkdir(folder, 0o700); err == nil {
		err = syncFolder(b.dir)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	part := filepath.Join(folder, asidePart+it.Name)
	if err := errors.Join(os.RemoveAll(part), os.Mkdir(part, 0o700)); err != nil {
		return err
	}
	if err := atomicfile.WriteFile(filepath.Join(part, asideID), []byte(id)); err != nil {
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
	if err := os.Rename(part, b.asideOf(asideNew, it.Name)); err != nil {
		return err
	}
	it.SetAside = true
	return syncFolder(folder)
}

// keepAside brings what was set aside into [SetAside], once the restore is through: each
// store and file in the place of what an earlier restore of the same one left there, and
// beside those of the others. What fails here is made up for by the next start.
func (b *beginning) keepAside(ctx context.Context, items []*item) {
	folder := b.path(asideNew)
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), asidePart) {
			_ = os.RemoveAll(filepath.Join(folder, e.Name()))
			continue
		}
		_ = b.keep(ctx, e.Name())
	}
	_ = os.Remove(folder) // when it is empty
	for _, it := range items {
		if it.SetAside {
			it.SetAside = b.isAside(it.Name, b.asideID(it)) || it.again
		}
	}
}

// keep is keepAside for name alone. A file that is still the live one was not replaced, in
// a start that was cut short and whose snapshot is gone: it is no copy, and goes.
func (b *beginning) keep(ctx context.Context, name string) error {
	from, to := b.asideOf(asideNew, name), b.asideOf(SetAside, name)
	if there, err := exists(from); err != nil || !there {
		return err
	}
	if same, err := sameFile(ctx, filepath.Join(from, name), b.path(name)); err != nil {
		return err
	} else if same {
		return os.RemoveAll(from)
	}
	if err := os.Mkdir(b.path(SetAside), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	// Until the new one has the name the next start finds it in [asideNew].
	if err := errors.Join(os.RemoveAll(b.path(asideOld)), syncFolder(b.dir)); err != nil {
		return err
	}
	if err := os.Rename(to, b.path(asideOld)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	if err := errors.Join(syncFolder(b.path(SetAside)), syncFolder(b.path(asideNew))); err != nil {
		return err
	}
	return os.RemoveAll(b.path(asideOld))
}

// sameFile reports whether the file a, which was set aside, is the file live still: linked,
// or copied where there are no hard links.
func sameFile(ctx context.Context, a, live string) (bool, error) {
	x, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	y, err := os.Stat(live)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if os.SameFile(x, y) || x.Size() != y.Size() {
		return os.SameFile(x, y), nil
	}
	_, sumA, errA := hashFile(ctx, a)
	_, sumLive, errLive := hashFile(ctx, live)
	return sumA == sumLive, errors.Join(errA, errLive)
}
