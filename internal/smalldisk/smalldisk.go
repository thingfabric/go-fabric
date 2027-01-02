// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package smalldisk is test support: a file system of its own, small enough to
// fill. What a store does on a full disk shows on one alone: SQLite's files need
// blocks at other moments than its writes do, and no error injected above the
// file system tells when.
//
// Filling a disk is safe on that file system and nowhere else. So [Disk.Fill]
// first makes sure of where it is, and writes no more than the disk can hold,
// whatever the writes answer.
package smalldisk

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const (
	// imageMiB is the size of the disk [New] makes.
	imageMiB = 8
	// fillLimit is the most a fill writes: the image and a little.
	fillLimit = (imageMiB + 1) << 20
	// largest is the largest file system a fill takes for a small disk.
	largest = 64 << 20
	// ballast is the file that fills the disk.
	ballast = "ballast"
)

// Disk is a mounted disk image; it goes with the test.
type Disk struct {
	// Dir is where it is mounted.
	Dir string
	tb  testing.TB
}

// Fill takes every free block. On a directory that is not the top of a small file
// system of its own the test fails, and nothing is written.
func (d *Disk) Fill() {
	d.tb.Helper()
	if err := fill(d.Dir, fillLimit); err != nil {
		d.tb.Fatal(err)
	}
}

// Free gives the blocks [Disk.Fill] took back.
func (d *Disk) Free() {
	d.tb.Helper()
	if err := os.Remove(filepath.Join(d.Dir, ballast)); err != nil {
		d.tb.Fatal(err)
	}
}

// fill writes at most limit bytes into dir, until the file system takes no more.
func fill(dir string, limit int64) error {
	if err := checkSmall(dir); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ballast), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the disk of the test
	if err != nil {
		return err
	}
	var written int64
	for n := int64(1 << 16); n > 0 && written < limit; {
		took, err := f.Write(make([]byte, min(n, limit-written)))
		written += int64(took)
		if err != nil {
			n /= 2 // the rest in smaller pieces
		}
	}
	// The blocks are taken once the file system has written them.
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if written >= limit {
		return errors.Join(fmt.Errorf("smalldisk: %s took %d bytes and is not full", dir, written), os.Remove(f.Name()))
	}
	return nil
}

// checkSmall refuses a dir that is not the mount point of a file system of at most
// [largest] bytes.
func checkSmall(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("smalldisk: %q is no absolute path", dir)
	}
	own, size, err := fileSystem(dir)
	if err != nil {
		return err
	}
	parent, _, err := fileSystem(filepath.Dir(filepath.Clean(dir)))
	if err != nil {
		return err
	}
	if own == parent {
		return fmt.Errorf("smalldisk: %s is no mount point", dir)
	}
	if size == 0 || size > largest {
		return fmt.Errorf("smalldisk: %s is on a file system of %d bytes, more than %d", dir, size, largest)
	}
	return nil
}
