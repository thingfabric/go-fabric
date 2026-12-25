// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package message

import (
	"errors"
	"fmt"
)

// Errors of [Header.MarshalPacket].
var (
	// ErrGroupHeader is returned for a group-session header that lacks
	// the destination group id or the source node id, or names a
	// destination node id. Mirrors the InternalError of matter.js
	// packages/protocol/src/codec/MessageCodec.ts:492-499 at effbe2151
	// (encodePacketHeader).
	ErrGroupHeader = errors.New("message: a group header names a group and its sender, and no destination node")

	// ErrEncodeExtensions is returned for a header that carries Message
	// Extensions: matter.js encodes none (MessageCodec.ts:452-454 at
	// effbe2151, encodePacket: "Message extensions not supported when
	// encoding a packet").
	ErrEncodeExtensions = errors.New("message: message extensions cannot be encoded")
)

// MarshalPacket encodes the header of an outbound packet, refusing what
// matter.js refuses to encode. Mirrors matter.js
// packages/protocol/src/codec/MessageCodec.ts at effbe2151:
//
//   - MessageCodec.ts:451-456 encodePacket — a header with Message Extensions is not
//     encoded (:452-454, [ErrEncodeExtensions]);
//   - :483-516 encodePacketHeader — a group-session header must carry the
//     destination group id and the source node id and no destination node
//     id (:492-499, [ErrGroupHeader]);
//   - a unicast header naming a destination group id is refused
//     ([ErrUnicastGroupDestination]). matter.js's encodePacketHeader does
//     not check this (MessageCodec.ts:492-515); its decoder (hasDestGroupId, :233-235)
//     and chip's (kDestinationGroupIdPresent, MessageHeader.cpp:212-217 at
//     043d5633) discard such a header;
//   - MessageCodec.ts:500-515 — the fields go out in the fixed order of the Message
//     Header (Core §4.4.1), the destination last.
//
// The unchecked encoder behind it is unexported: [Header.AAD] re-encodes
// with it for a header built in memory, and every sender goes through
// MarshalPacket.
func (h Header) MarshalPacket() ([]byte, error) {
	// The reserved DSIZ 0b11 is refused: every receiver discards it
	// ([UnmarshalHeader]; matter.js MessageCodec.ts:220-223 at effbe2151,
	// chip kDestinationNodeIdPresent, MessageHeader.cpp:197-201 at 043d5633).
	// matter.js's encoder would write it: it sets both flags and writes both
	// fields of a header that carries both ids (HasDestNodeId,
	// MessageCodec.ts:501-505; destNodeId, :513-514).
	// BD-Matter-MessageCodec-EncoderRefusesDiscardedDestination.
	if h.DestSize > DestGroup {
		return nil, fmt.Errorf("%w: 0b%02b", ErrReservedDestSize, h.DestSize)
	}
	if h.HasExtension || len(h.MessageExtension) > 0 {
		return nil, ErrEncodeExtensions
	}
	if h.SessionType == SessionGroup && (h.DestSize != DestGroup || !h.HasSourceNodeID) {
		return nil, ErrGroupHeader
	}
	if h.SessionType == SessionUnicast && h.DestSize == DestGroup {
		return nil, ErrUnicastGroupDestination
	}
	// The unsecured node-id rule (UnmarshalHeader, ErrUnsecuredNodeIDs) is
	// the decoder's alone, as matter.js's encodePacketHeader refuses only
	// the group case (MessageCodec.ts:492-499 at effbe2151); the senders
	// name one node id by construction (bridge/reply.go, bridge/ackpump.go).
	return h.marshal(), nil
}

// ErrEncodeSecuredExtensions is returned for a protocol header that carries
// Secured Extensions: matter.js encodes none (MessageCodec.ts:441-443 at
// effbe2151, encodePayload: "Security extensions not supported when
// encoding a payload").
var ErrEncodeSecuredExtensions = errors.New("message: secured extensions cannot be encoded")

// MarshalPayload encodes the protocol header of an outbound message,
// refusing what matter.js refuses to encode — the payload-side twin of
// [Header.MarshalPacket]. Mirrors matter.js
// packages/protocol/src/codec/MessageCodec.ts:440-449 (encodePayload) at
// effbe2151: a header with Secured Extensions is not encoded (:441-443,
// [ErrEncodeSecuredExtensions]); otherwise the bytes are those of
// encodePayloadHeader (:518-543), which checks nothing. The unchecked
// encoder behind it is unexported; every sender goes through
// MarshalPayload.
func (h ProtocolHeader) MarshalPayload() ([]byte, error) {
	if h.HasSecuredExt || len(h.SecuredExtension) > 0 {
		return nil, ErrEncodeSecuredExtensions
	}
	return h.marshal(), nil
}
