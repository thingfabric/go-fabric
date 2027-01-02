// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build darwin || linux

package smalldisk

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// prefix begins the name of each disk's directory; the process id follows.
const prefix = "go-fabric-smalldisk-"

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
	return uint64(st.Dev), fs.Blocks * uint64(fs.Bsize), nil //nolint:gosec,unconvert // an id, compared; the types differ by OS
}
