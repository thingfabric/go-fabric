// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build windows

package store

import (
	"errors"
	"syscall"
)

// The access right and the exit code processAlive reads.
const (
	processQueryLimitedInformation = 0x1000
	stillActive                    = 259
)

// processAlive reports that a process with pid runs: it opens and has not
// exited, or it exists and refuses this process access.
func processAlive(pid int) bool {
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid)) //nolint:gosec // a pid read from the lock's own file, positive
	if err != nil {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
