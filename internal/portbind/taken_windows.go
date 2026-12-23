// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build windows

package portbind

import (
	"errors"
	"syscall"
)

// wsaeaddrinuse is Winsock's WSAEADDRINUSE, the code a bind on a taken
// port returns on Windows. The standard library does not name it: its
// syscall.EADDRINUSE is an invented value there (APPLICATION_ERROR + 2,
// zerrors_windows.go:13-19 in go1.27.4's syscall), Errno.Is maps no
// Winsock code onto it (syscall_windows.go:189-215), and
// types_windows.go:31-34 defines WSAEACCES but not WSAEADDRINUSE. The
// value is golang.org/x/sys/windows's (zerrors_windows.go:2680,
// WSAEADDRINUSE = 10048), stated here so the module keeps x/sys
// indirect.
const wsaeaddrinuse syscall.Errno = 10048

// Taken reports whether err is a bind that failed because the port is
// taken (WSAEADDRINUSE) or excluded for this protocol (WSAEACCES,
// 10013): Windows reserves TCP port ranges that UDP does not share, so
// the TCP twin of an auto-assigned UDP port can be unbindable while
// another pair is not (#732). matter.js retries on "address in use"
// alone (packages/general/src/net/Network.ts:76-83 at effbe2151,
// ServerNetworkRuntime.ts:220); the WSAEACCES retry is a recorded
// divergence (notes/parity/by_design.md
// BD-Matter-PortPairRetryWSAEACCES). os.ErrPermission does not stand in
// for it: Errno.Is maps WSAEACCES onto nothing. syscall.EADDRINUSE is accepted
// as well: no socket call returns it on Windows, but a wrapper or test
// double that names the condition in Go's portable spelling does.
func Taken(err error) bool {
	return errors.Is(err, wsaeaddrinuse) ||
		errors.Is(err, syscall.WSAEACCES) ||
		errors.Is(err, syscall.EADDRINUSE)
}

// Excluded reports whether err is a bind refused because the port lies in
// a range Windows excludes for the protocol (WSAEACCES, 10013): the
// Hyper-V / WinNAT reservations `netsh int ipv4 show excludedportrange`
// lists. Such a range is tens of ports wide, and Windows hands
// auto-assigned UDP ports out in sequence, so the next pair the OS assigns
// lies in the same range (#784); [RetryAddr] leaves it.
func Excluded(err error) bool {
	return errors.Is(err, syscall.WSAEACCES)
}
