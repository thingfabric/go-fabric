// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"thingfabric.dev/go-fabric/internal/atomicfile"
)

// syncFolder brings the names in the folder dir to the disk. Windows syncs no
// directory.
func syncFolder(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return syncFile(dir, os.O_RDONLY)
}

func syncFile(path string, flag int) error {
	f, err := os.OpenFile(path, flag, 0) //nolint:gosec // the host's directory
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// replaceFolder gives the folder from the name of to, in the directory dir; old is the
// name under which the former one goes.
func replaceFolder(dir, from, to, old string) error {
	if err := dropFolder(dir, to, old); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
		return err
	}
	return syncFolder(dir)
}

// dropFolder removes the folder name of dir. It loses its name first, so that nobody
// finds a part of it.
func dropFolder(dir, name, old string) error {
	if err := os.RemoveAll(filepath.Join(dir, old)); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, old)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := syncFolder(dir); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(dir, old))
}

// linkOrCopy gives the content of the file from a second name, to. A file that is
// replaced later by a rename keeps its content under it; where the file system has no
// hard links it is copied.
func linkOrCopy(ctx context.Context, from, to string) error {
	if err := os.Link(from, to); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return copyFile(ctx, from, to)
	}
	if err := syncFile(to, os.O_RDWR); err != nil && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	return nil
}

// copyFile writes a synced copy of the file from, which only its owner can read.
func copyFile(ctx context.Context, from, to string) error {
	src, err := os.Open(from) //nolint:gosec // the host's directory
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := atomicfile.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, &ctxReader{ctx: ctx, r: src}); err != nil {
		dst.Discard()
		return err
	}
	return dst.Commit()
}

// resolved is the file path leads to: of a symbolic link its target, for a rename onto
// the link would replace the link.
func resolved(path string) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

// holdsSomething reports whether there is a file at path that is not empty.
func holdsSomething(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.Size() > 0, err
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// sortedNames are the keys of set in order.
func sortedNames(set map[string]bool) []string { return slices.Sorted(maps.Keys(set)) }

// ownersAlone takes the access of everybody but the owner from the file or folder at path,
// which need not be there. What a symbolic link puts outside of dir is not the package's
// to change.
func ownersAlone(dir, path string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if rel, err := filepath.Rel(root, target); err != nil || !filepath.IsLocal(rel) {
		return nil //nolint:nilerr // it is elsewhere
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm()&0o077 == 0 {
		return err
	}
	mode := fs.FileMode(0o600)
	if info.IsDir() {
		mode = 0o700
	}
	return os.Chmod(target, mode)
}
