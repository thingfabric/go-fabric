// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package atomicfile writes a file as a whole: whoever reads its path, after a
// power cut too, finds the former content or the new one, and what a process that
// was killed left of a write goes with the next write to the same path.
package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
)

// partInfix stands between the name of the file and the random digits of one that
// is being written.
const partInfix = ".part-"

// File is the new content of a path while it is written. One goroutine uses it,
// and ends it with Commit or Discard.
type File struct {
	f    *os.File
	path string
	// syncDir syncs a directory; a test replaces it.
	syncDir func(dir string) error
}

// written are the names of the files being written in this process, which the
// writer of the same path does not take for leftovers. The lock is held over
// making a file and over looking for leftovers, so a file is never seen without
// its name here.
var (
	writtenMu sync.Mutex
	written   = map[string]bool{}
)

// Create starts writing the content of path, in a file of its directory that only
// its owner can read. It removes what a former process left of a write to path. A
// path belongs to one process: what another one is writing to it counts as such a
// leftover, and that process's Commit fails.
func Create(path string) (*File, error) {
	writtenMu.Lock()
	defer writtenMu.Unlock()
	removeLeftovers(path)
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+partInfix+"*")
	if err != nil {
		return nil, err
	}
	written[filepath.Base(f.Name())] = true
	return &File{f: f, path: path, syncDir: syncDir}, nil
}

// removeLeftovers removes the files of ended writes to path. One that cannot be
// removed stays for the next writer.
func removeLeftovers(path string) {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // the write says what is wrong with the directory
	}
	for _, e := range entries {
		digits, ok := strings.CutPrefix(e.Name(), filepath.Base(path)+partInfix)
		if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" || !e.Type().IsRegular() || written[e.Name()] {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// Write implements [io.Writer].
func (f *File) Write(p []byte) (int, error) { return f.f.Write(p) }

// Commit puts what was written in the place of path and returns once it is on
// stable storage, the name included. On an error path has its former content,
// unless the error is the last step's, the sync of the directory: then it has the
// new one, which a power cut may undo.
func (f *File) Commit() error {
	err := f.f.Sync()
	if err != nil {
		f.Discard()
		return err
	}
	if err = f.f.Close(); err == nil {
		err = os.Rename(f.f.Name(), f.path)
	}
	if err != nil {
		f.Discard()
		return err
	}
	f.ended()
	err = f.syncDir(filepath.Dir(f.path))
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		return nil // a file system without a sync for directories
	}
	return err
}

// Discard gives the write up; path keeps its content.
func (f *File) Discard() {
	_ = f.f.Close()
	_ = os.Remove(f.f.Name())
	f.ended()
}

// ended releases the name of the file, which is gone.
func (f *File) ended() {
	writtenMu.Lock()
	defer writtenMu.Unlock()
	delete(written, filepath.Base(f.f.Name()))
}

// WriteFile puts data in the place of path as [File.Commit] does.
func WriteFile(path string, data []byte) error {
	f, err := Create(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Discard()
		return err
	}
	return f.Commit()
}

// syncDir syncs the directory dir. Windows has no such call for a directory; the
// rename is the last step there.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // G304: the directory of the file just written
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
