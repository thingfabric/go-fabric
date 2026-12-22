// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !windows

package portbind

import (
	"errors"
	"syscall"
)

// Taken reports whether err is a bind that failed because the port is
// taken (EADDRINUSE) — matter.js's only retryable bind error: Network.ts
// maps "EADDRINUSE" to AddressInUseError
// (packages/general/src/net/Network.ts:76-77 at effbe2151), and
// ServerNetworkRuntime.ts:220 retries on it alone.
func Taken(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}

// Excluded reports whether err is a bind refused because the port lies in
// a range the operating system excludes for the protocol. Only Windows
// has such ranges (WSAEACCES); elsewhere a refused bind is no reason to
// leave the port the OS assigned, so Excluded is false.
func Excluded(error) bool { return false }
