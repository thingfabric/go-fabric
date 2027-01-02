// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package smalldisk

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// prefix begins the name of each disk's directory; the process id follows.
const prefix = "go-fabric-smalldisk-"

// New mounts an empty disk of 8 MiB, which macOS lets a user without rights of its
// own do (hdiutil). It is detached at the end of the test, and the one of a test
// that was killed with the next New.
func New(tb testing.TB) *Disk {
	tb.Helper()
	detachLeft()
	// Not in tb.TempDir, whose removal would not wait for the detach.
	dir, err := os.MkdirTemp("", prefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		tb.Fatal(err)
	}
	image, mount := filepath.Join(dir, "disk.dmg"), filepath.Join(dir, "disk")
	tb.Cleanup(func() {
		if err := remove(dir); err != nil {
			tb.Error(err)
		}
	})
	err = errors.Join(
		os.Mkdir(mount, 0o700),
		hdiutil("create", "-quiet", "-size", strconv.Itoa(imageMiB)+"m", "-fs", "HFS+", "-volname", filepath.Base(dir), image),
		hdiutil("attach", "-quiet", "-nobrowse", "-mountpoint", mount, image),
	)
	if err == nil {
		err = checkSmall(mount)
	}
	if err != nil {
		tb.Fatal(err)
	}
	return &Disk{Dir: mount, tb: tb}
}

// remove detaches the disk of dir, if it is mounted, and removes dir.
func remove(dir string) error {
	mount := filepath.Join(dir, "disk")
	if own, _, err := fileSystem(mount); err == nil {
		if parent, _, err := fileSystem(dir); err != nil || own != parent {
			if err := hdiutil("detach", "-quiet", "-force", mount); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(dir)
}

// detachLeft removes the disks of processes that ended without their cleanup.
func detachLeft() {
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), prefix+"*"))
	for _, dir := range left {
		pid, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(dir), prefix), "-")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
			_ = remove(dir)
		}
	}
}

func hdiutil(args ...string) error {
	out, err := exec.Command("hdiutil", args...).CombinedOutput() //nolint:gosec,noctx // the arguments above; ends by itself
	if err != nil {
		return errors.Join(errors.New("hdiutil "+args[0]+": "+string(out)), err)
	}
	return nil
}

// fileSystem is the device dir is on and the size of its file system.
func fileSystem(dir string) (device, size uint64, err error) {
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); err != nil {
		return 0, 0, &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0, 0, &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	return uint64(st.Dev), fs.Blocks * uint64(fs.Bsize), nil //nolint:gosec // an id, compared
}
