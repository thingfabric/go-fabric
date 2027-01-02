// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package smalldisk

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// New mounts an empty tmpfs of 8 MiB, which takes CAP_SYS_ADMIN; without it the test is
// skipped. It is unmounted at the end of the test, and the one of a test that was killed
// with the next New.
func New(tb testing.TB) *Disk {
	tb.Helper()
	detachLeft()
	dir, err := os.MkdirTemp("", prefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := remove(dir); err != nil {
			tb.Error(err)
		}
	})
	mount := filepath.Join(dir, "disk")
	if err := os.Mkdir(mount, 0o700); err != nil {
		tb.Fatal(err)
	}
	err = syscall.Mount("tmpfs", mount, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV, "mode=0700,size="+strconv.Itoa(imageMiB)+"m")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		tb.Skip("nothing is shown about a full disk here: a file system small enough to fill takes the right to mount one. " +
			"A limit on the size of a file is no stand-in, as SQLite reads its EFBIG as a broken disk, not a full one. " +
			"Run the test as root, or on macOS")
	}
	if err == nil {
		err = checkSmall(mount)
	}
	if err != nil {
		tb.Fatal(err)
	}
	return &Disk{Dir: mount, tb: tb}
}

// remove unmounts the disk of dir, if it is mounted, and removes dir.
func remove(dir string) error {
	mount := filepath.Join(dir, "disk")
	if own, _, err := fileSystem(mount); err == nil {
		if parent, _, err := fileSystem(dir); err != nil || own != parent {
			if err := syscall.Unmount(mount, syscall.MNT_DETACH); err != nil {
				return &os.PathError{Op: "unmount", Path: mount, Err: err}
			}
		}
	}
	return os.RemoveAll(dir)
}
