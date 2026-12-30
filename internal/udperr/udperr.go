// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package udperr classifies the error of a read on a UDP socket: [Oversized]
// reports that one datagram was longer than the receive buffer, which says
// nothing about the socket, so a receive loop drops that datagram and reads
// on.
package udperr
