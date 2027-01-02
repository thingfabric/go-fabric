// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !darwin && !linux

package smalldisk

import (
	"errors"
	"testing"
)

// New skips the test: no small file system is made here.
func New(tb testing.TB) *Disk {
	tb.Helper()
	tb.Skip("no file system small enough to fill is made on this OS; macOS and, for root, Linux make one")
	return nil
}

// fileSystem knows no file system here, so nothing is ever filled.
func fileSystem(string) (device, size uint64, err error) { return 0, 0, errors.ErrUnsupported }
