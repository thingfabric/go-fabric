// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"errors"
	"os"
	"syscall"
)

// osLocks: flock(2) is the instance lock here.
const osLocks = true

// lockFD takes an exclusive flock on f without waiting; held reports that
// another open file description holds it.
func lockFD(f *os.File) (held bool, err error) {
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // a descriptor fits an int
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

// unlockFD frees the lock on f. Closing f alone frees it only once every copy of
// the descriptor is closed, and a child process this one starts has one between its
// fork and its exec.
func unlockFD(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) //nolint:gosec // a descriptor fits an int
}
