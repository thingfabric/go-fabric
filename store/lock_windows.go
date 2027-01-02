// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build windows

package store

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// osLocks: LockFileEx is the instance lock here.
const osLocks = true

// The LockFileEx flags and the error of a region another handle locks.
const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
	errorLockViolation      = syscall.Errno(33)
)

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

// lockFD takes an exclusive lock on the first byte of f without waiting;
// held reports that another handle holds it. Closing the handle releases
// it.
func lockFD(f *os.File) (held bool, err error) {
	var ol syscall.Overlapped
	r, _, e := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r != 0 {
		return false, nil
	}
	if errors.Is(e, errorLockViolation) {
		return true, nil
	}
	return false, e
}

// unlockFD leaves the release to the close of f, which is the handle's alone.
func unlockFD(*os.File) {}
