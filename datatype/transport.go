// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package datatype

// The transport identifiers go beyond matter.js, which brands none of them;
// the package doc names the lines that show it.

// SessionID identifies a secure or unsecured session in the message header —
// the local id a node allocates and the peer's id it stamps on outgoing
// messages alike: the wire knows one quantity, so Go names one type and keeps
// the two apart by field name. Width as matter.js reads and writes it
// (packages/protocol/src/codec/MessageCodec.ts:226 readUInt16, :509
// writeUInt16); the header is read so before its session type, group or
// unicast, is known (:229).
type SessionID uint16

// UnsecuredSessionID is the session id of the unicast unsecured session.
// Mirrors matter.js packages/protocol/src/codec/MessageCodec.ts:33
// (UNICAST_UNSECURE_SESSION_ID = 0x0000).
const UnsecuredSessionID SessionID = 0x0000

// ExchangeID identifies an exchange within a session in the protocol header.
// Width as matter.js reads and writes it
// (packages/protocol/src/codec/MessageCodec.ts:467 readUInt16, :536).
type ExchangeID uint16

// MessageCounter is a message counter: the counter of the message header and
// the acknowledged counter of the protocol header are the same space. Width
// as matter.js reads and writes them
// (packages/protocol/src/codec/MessageCodec.ts:276 readUInt32, :511; acked
// counter :470 readUInt32, :541).
type MessageCounter uint32
