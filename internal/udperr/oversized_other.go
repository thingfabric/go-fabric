// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build !windows

package udperr

import (
	"errors"
	"syscall"
)

// Oversized reports whether err says that one datagram was too long. A
// read that meets a datagram longer than its buffer cuts it here and
// returns no error; EMSGSIZE is about the size of a message wherever it
// comes from, never about the socket.
func Oversized(err error) bool { return errors.Is(err, syscall.EMSGSIZE) }

// gone reports the system's own errors for a descriptor that is no socket.
func gone(err error) bool {
	return errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.ENOTSOCK)
}
