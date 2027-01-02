// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package udperr classifies the error of a call on a UDP socket: [Oversized]
// reports that one datagram was longer than the receive buffer, which says
// nothing about the socket, so a receive loop drops that datagram and reads
// on; [Gone] reports that there is no socket any more, so no later call can
// succeed.
package udperr

import (
	"errors"
	"net"
)

// Gone reports whether err says that the socket is closed or its descriptor is no
// socket.
func Gone(err error) bool { return errors.Is(err, net.ErrClosed) || gone(err) }
