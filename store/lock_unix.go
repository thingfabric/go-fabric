// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build unix

package store

import (
	"errors"
	"syscall"
)

// processAlive reports that a process with pid exists: signal 0 reaches
// it, or it exists and refuses the signal (EPERM) — lock-utils.ts:159-169.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
