// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

//go:build !windows

package portbind

import (
	"errors"
	"syscall"
)

// Taken reports whether err is a bind that failed because the port is
// taken (EADDRINUSE) — matter.js's only retryable bind error: Network.ts
// maps "EADDRINUSE" to AddressInUseError
// (packages/general/src/net/Network.ts:76-77 at db91886c), and
// ServerNetworkRuntime.ts:220 retries on it alone.
func Taken(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE)
}
