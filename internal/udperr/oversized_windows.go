// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build windows

package udperr

import (
	"errors"
	"syscall"
)

// wsaemsgsize is Winsock's WSAEMSGSIZE, the code a read returns on Windows
// for a datagram longer than the receive buffer. The standard library does
// not name it: its syscall.EMSGSIZE is an invented value there
// (zerrors_windows.go:78 in go1.27.5's syscall). The value is
// golang.org/x/sys/windows's (zerrors_windows.go:2672 in v0.51.0,
// WSAEMSGSIZE = 10040), stated here so the module keeps x/sys indirect.
// wsaenotsock is its WSAENOTSOCK, for a handle that is no socket.
const (
	wsaemsgsize syscall.Errno = 10040
	wsaenotsock syscall.Errno = 10038
)

// Oversized reports whether err is a read of a datagram longer than the
// receive buffer. Windows returns it as an error, where the other systems
// cut the datagram and return none (net/udpsock_test.go:430 in go1.27.5).
// The datagram is consumed: the next read returns the one after it.
// syscall.EMSGSIZE is accepted as well: no socket call returns it on
// Windows, but a wrapper or test double that names the condition in Go's
// portable spelling does.
func Oversized(err error) bool {
	return errors.Is(err, wsaemsgsize) || errors.Is(err, syscall.EMSGSIZE)
}

// gone reports the system's own errors for a descriptor that is no socket.
func gone(err error) bool {
	return errors.Is(err, wsaenotsock) || errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.ENOTSOCK)
}
