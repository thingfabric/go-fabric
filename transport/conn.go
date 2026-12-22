// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package transport names what the layers above the wire need from a
// Matter transport, independent of which one carried a message: the
// connection a request arrived on, so the reply goes back on it.
//
// The concrete transports live in the sub-packages: transport/udp
// (datagrams, MRP on top), transport/tcp (length-framed stream,
// reliable) and transport/btp (the Bluetooth Transport Protocol, a BLE
// connection's session). Mirrors matter.js's split between the channel abstraction
// and its UDP / TCP implementations, of which the TCP one declares
// itself reliable
// (packages/protocol/src/transport/tcp/TcpChannel.ts:44
// `readonly isReliable = true as const`).
package transport

import "net"

// Conn is the connection a Matter message arrived on and its reply
// leaves on.
//
// Reliable reports whether the carrier itself guarantees delivery. On
// a reliable connection Matter's MRP is not used: no retransmission,
// no acknowledgement requested, no standalone or piggybacked
// acknowledgement sent. Mirrors matter.js
// packages/protocol/src/session/Session.ts:368-370 at effbe2151
// (`usesMrp = supportsMRP && !channel?.isReliable`).
//
// MaxMessageSize is the largest Matter message — headers and MIC
// included — one Send ships: matter.js's Channel.maxPayloadSize, a member
// of every channel (packages/general/src/net/Channel.ts:25-26 at
// effbe2151), not a capability some carriers lack. The bridge bounds a
// reply over a reliable connection by it, so a wrapper that dropped it
// would silently fall back to the UDP chunk limits; as a method of the
// interface a wrapper cannot (review decision E21). Zero or less names
// no maximum of the carrier's own, and replies keep the UDP limits.
type Conn interface {
	// Send ships one complete Matter message (message header and
	// payload). The transport adds whatever framing it needs.
	Send(msg []byte) error
	// Remote is the peer's address.
	Remote() net.Addr
	// Reliable reports whether the carrier guarantees delivery.
	Reliable() bool
	// MaxMessageSize is the largest message Send accepts; zero or less
	// names none.
	MaxMessageSize() int
}
