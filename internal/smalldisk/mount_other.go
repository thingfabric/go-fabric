// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !darwin

package smalldisk

import (
	"errors"
	"testing"
)

// New skips the test: this operating system mounts no disk image for a user
// without rights of its own.
func New(tb testing.TB) *Disk {
	tb.Helper()
	tb.Skip("this OS mounts no disk image without root; macOS does (GOOS darwin)")
	return nil
}

// fileSystem knows no file system here, so nothing is ever filled.
func fileSystem(string) (device, size uint64, err error) { return 0, 0, errors.ErrUnsupported }
