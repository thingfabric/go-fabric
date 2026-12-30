// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package message

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"thingfabric.dev/go-fabric/datatype"
)

// Message Flags bit layout (Core Spec §4.4.1.1).
//
//	Bits 7-4: Version (always 0 in this protocol revision)
//	Bit  3:   reserved (0)
//	Bit  2:   S — Source Node ID present
//	Bits 1-0: DSIZ — Destination Node ID size encoding
const (
	msgFlagVersionMask = 0xF0
	msgFlagVersion0    = 0x00
	msgFlagSourcePres  = 0x04
	msgFlagDSizMask    = 0x03
)

// DestSize encodes the Destination Node ID width.
type DestSize uint8

// DestSize values.
const (
	DestNone   DestSize = 0b00 // no destination node id
	DestNodeID DestSize = 0b01 // 64-bit destination node id
	DestGroup  DestSize = 0b10 // 16-bit group destination
)

// Security Flags bit layout (Core Spec §4.4.1.3).
//
//	Bit  7:   P — Privacy enhancement
//	Bit  6:   C — Control message
//	Bit  5:   MX — Message Extensions present
//	Bits 4-2: reserved (0)
//	Bits 1-0: Session Type (0 = unicast, 1 = group)
const (
	// secFlagSessionTypeMask isolates the 2-bit Session Type. Mirrors
	// matter.js MessageCodec.ts SecurityFlag.SessionTypeMask (0b11).
	secFlagSessionTypeMask = 0x03
	secFlagControl         = 0x40
	secFlagPrivacy         = 0x80
	secFlagExtensions      = 0x20
)

// SessionType values.
type SessionType uint8

// SessionType values.
const (
	// SessionUnicast (type 0) carries every unicast message: the
	// unsecured session's and every secured PASE or CASE session's alike.
	// What makes a unicast message unsecured is its session id,
	// [datatype.UnsecuredSessionID], not its type.
	SessionUnicast SessionType = 0
	// SessionGroup (type 1) carries group messages.
	SessionGroup SessionType = 1
)

// Header is the decoded form of the Matter unencrypted message
// header. The header always consumes 8 bytes; SourceNodeID and
// DestNodeID add another 0–10 bytes depending on Flags.
type Header struct {
	// SessionID identifies the secure session — 0 for unsecured.
	SessionID datatype.SessionID

	// MessageCounter is the per-session monotonic counter.
	MessageCounter datatype.MessageCounter

	// HasSourceNodeID flips the Flags S bit when set.
	HasSourceNodeID bool
	SourceNodeID    uint64

	DestSize     DestSize
	DestNodeID   uint64 // 64-bit destination
	DestGroupID  uint16 // 16-bit group
	SessionType  SessionType
	Privacy      bool
	Control      bool
	HasExtension bool

	// MessageExtension carries the Message Extensions block (Core Spec
	// §4.4.1.7) when HasExtension is set. The block is reserved in Matter
	// 1.x, but it is part of the message header and therefore part of the
	// AEAD additional authenticated data ([Header.AAD] feeds the AAD in
	// channel.Session.Decrypt), so it must round-trip through encode/decode
	// or authentication of any frame that carries it would fail.
	MessageExtension []byte

	// Raw holds the exact on-the-wire header bytes UnmarshalHeader
	// consumed. It is the AEAD additional authenticated data: matter.js
	// authenticates the raw received header, not a re-encoded copy
	// (packages/protocol/src/protocol/ExchangeManager.ts:295-296 at
	// 2fc8945be: the datagram less the application payload), so a
	// reserved wire bit that does not round-trip through the encoder cannot
	// break authentication. Nil for headers built in memory; [Header.AAD]
	// falls back to the encoder of [Header.MarshalPacket] in that case.
	Raw []byte
}

// Errors.
var (
	// ErrTruncated is returned when the wire payload ends before a
	// complete header is read.
	ErrTruncated = errors.New("message: truncated header")

	// ErrUnsupportedVersion is returned for non-zero version bits.
	ErrUnsupportedVersion = errors.New("message: unsupported header version")

	// ErrReservedDestSize is returned when the DSIZ field carries the
	// reserved 0b11 value.
	ErrReservedDestSize = errors.New("message: reserved DSIZ value")

	// ErrUnsupportedSessionType is returned when the Security Flags carry
	// a Session Type other than unicast (0) or group (1). Mirrors the
	// guard in matter.js MessageCodec.ts decodeFixedHeader.
	ErrUnsupportedSessionType = errors.New("message: unsupported session type")

	// ErrControlMessage is returned when the Security Flags carry the
	// Control (C) bit. Control messages are not implemented (Matter 1.x
	// reserves them); matter.js MessageCodec.ts decodeFixedHeader rejects
	// them the same way.
	ErrControlMessage = errors.New("message: control messages not supported")

	// ErrUnicastGroupDestination is returned for a unicast session type
	// whose DSIZ names a destination group id. Mirrors matter.js
	// packages/protocol/src/codec/MessageCodec.ts:233-235 at 2fc8945be
	// ("Unicast session cannot have destination group id.") and chip
	// src/transport/raw/MessageHeader.cpp:212-217 at 043d5633
	// (kDestinationGroupIdPresent outside a group session).
	ErrUnicastGroupDestination = errors.New("message: unicast session cannot have a destination group id")

	// ErrGroupSessionHeader is returned for a group session type without
	// a destination group id — none, or a destination node id, which is
	// MCSP — or without a source node id. Mirrors matter.js
	// MessageCodec.ts:242-250 at 2fc8945be, whose comment names MCSP as
	// what the CHIP SDK leaves out too; chip's SessionManager
	// leaves an MCSP message unprocessed (src/transport/SessionManager.cpp:1289-1297
	// at 043d5633).
	ErrGroupSessionHeader = errors.New("message: a group header names a group and its sender")
	// ErrUnsecuredNodeIDs is returned for an unsecured unicast message
	// (session type unicast, session id 0) with both node ids or with none. A
	// source node id says it is from the initiator, a destination node id that
	// it is from the responder. Mirrors matter.js MessageCodec.ts:236-241 at
	// 2fc8945be; chip discards such a message as well.
	ErrUnsecuredNodeIDs = errors.New("message: an unsecured header carries exactly one node id")

	// ErrExtensionLength is returned when an extension block's uint16
	// length prefix claims more bytes than remain in the buffer. Mirrors
	// the bounds check in matter.js
	// packages/protocol/src/codec/MessageCodec.ts decodePacket /
	// decodePayload, which reject a length exceeding the remaining size.
	ErrExtensionLength = errors.New("message: extension length exceeds buffer")
)

// appendExtension encodes a Matter extension block: a little-endian uint16
// length prefix followed by the bytes. Mirrors the length-delimited shape
// matter.js packages/protocol/src/codec/MessageCodec.ts reads back.
func appendExtension(buf, ext []byte) []byte {
	buf = binary.LittleEndian.AppendUint16(buf, uint16(len(ext))) //nolint:gosec // len bounded by MTU; see #20
	return append(buf, ext...)
}

// readExtension decodes a length-delimited extension block from the front
// of buf and returns the extension bytes plus the total bytes consumed
// (2 + length). It bounds-checks the length against the remaining buffer so
// a hostile or truncated length field cannot drive an out-of-range read —
// mirrors the guard added in matter.js MessageCodec.ts decodePacket /
// decodePayload. A zero-length block returns a nil slice so it round-trips
// against a header built without an explicit extension.
func readExtension(buf []byte, what string) (ext []byte, consumed int, err error) {
	if len(buf) < 2 {
		return nil, 0, fmt.Errorf("%w: %s length prefix", ErrTruncated, what)
	}
	n := int(binary.LittleEndian.Uint16(buf))
	if n > len(buf)-2 {
		return nil, 0, fmt.Errorf("%w: %s claims %d of %d remaining", ErrExtensionLength, what, n, len(buf)-2)
	}
	if n == 0 {
		return nil, 2, nil
	}
	ext = make([]byte, n)
	copy(ext, buf[2:2+n])
	return ext, 2 + n, nil
}

// marshal encodes the message header into a fresh byte slice, unchecked:
// the encoder behind [Header.MarshalPacket] and [Header.AAD].
func (h Header) marshal() []byte {
	buf := make([]byte, 0, 18)
	flags := byte(msgFlagVersion0)
	if h.HasSourceNodeID {
		flags |= msgFlagSourcePres
	}
	flags |= byte(h.DestSize) & msgFlagDSizMask
	buf = append(buf, flags)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(h.SessionID))

	buf = append(buf, h.SecurityFlags())
	buf = binary.LittleEndian.AppendUint32(buf, uint32(h.MessageCounter))

	if h.HasSourceNodeID {
		buf = binary.LittleEndian.AppendUint64(buf, h.SourceNodeID)
	}
	switch h.DestSize {
	case DestNone:
		// no bytes
	case DestNodeID:
		buf = binary.LittleEndian.AppendUint64(buf, h.DestNodeID)
	case DestGroup:
		buf = binary.LittleEndian.AppendUint16(buf, h.DestGroupID)
	}
	if h.HasExtension {
		buf = appendExtension(buf, h.MessageExtension)
	}
	return buf
}

// SecurityFlags returns the Security Flags byte (Core Spec §4.4.1.3) this
// header encodes to — the same byte [Header.MarshalPacket] writes at offset 3.
//
// channel.Session.Encrypt and Decrypt take the byte from the header
// themselves; a caller that builds a nonce of its own (groups) reads it here
// or from [Header.NonceSecurityFlags].
//
// The byte is reconstructed from the typed fields, so the reserved bits 4-2
// read back as zero even when the received frame set them: UnmarshalHeader
// does not retain them. Where the exact received bytes matter — AEAD
// additional authenticated data — use [Header.AAD], which returns
// [Header.Raw] verbatim for a decoded header.
func (h Header) SecurityFlags() uint8 {
	secFlags := byte(h.SessionType) & secFlagSessionTypeMask
	if h.Privacy {
		secFlags |= secFlagPrivacy
	}
	if h.Control {
		secFlags |= secFlagControl
	}
	if h.HasExtension {
		secFlags |= secFlagExtensions
	}
	return secFlags
}

// NonceSecurityFlags returns the Security Flags byte that feeds the AEAD
// nonce (Core Spec §4.8.1.1: nonce[0] is the Security Flags byte as
// received). For a header decoded off the wire that is the exact byte
// the peer sent, reserved bits included — the peer built its nonce from
// that byte, and re-deriving it from the typed fields would zero bits
// 4-2 and fail the tag for any frame that set one. matter.js keeps the raw
// byte for the same reason (packages/protocol/src/codec/MessageCodec.ts:54;
// NodeSession.ts:300). A header built in memory has no wire byte and encodes
// to [Header.SecurityFlags], which is what MarshalPacket writes, so the two
// stay consistent for outbound frames.
func (h Header) NonceSecurityFlags() uint8 {
	if len(h.Raw) > 3 {
		return h.Raw[3]
	}
	return h.SecurityFlags()
}

// AAD returns the additional authenticated data that binds this header
// to its AEAD tag. When the header came off the wire ([Header.Raw]
// populated by UnmarshalHeader) the exact received bytes are returned;
// otherwise the header is re-encoded unchecked, with the bytes of
// [Header.MarshalPacket]. Mirrors matter.js
// authenticating the raw received header bytes — the AAD is the received
// datagram up to its application payload
// (packages/protocol/src/protocol/ExchangeManager.ts:296 at 2fc8945be),
// handed to session.decode (:344) and decrypted with
// (packages/protocol/src/session/NodeSession.ts:303) — while still letting
// the outbound path bind against a freshly-marshaled header.
func (h Header) AAD() []byte {
	if len(h.Raw) > 0 {
		return h.Raw
	}
	return h.marshal()
}

// SessionOrderKey is the order key of a datagram for transport/udp's
// ServeOrdered: the messages of one session are handled in arrival order. A
// unicast secure message is keyed by its session id, read from the
// unencrypted header without decoding it. An unsecured message (session id
// 0, the PASE and CASE handshakes) is keyed by the node id of the
// handshake's initiator — its destination node id when it has one (a
// response carries the initiator's ephemeral id there), else its source node
// id — which is the unit of matter.js's unsecured session
// (packages/protocol/src/protocol/ExchangeManager.ts:305-311 at 2fc8945be,
// `packet.header.destNodeId ?? packet.header.sourceNodeId`), so the
// unsecured counter window of one initiator ([mrp.Window], keyed by the
// same peer) sees its counters in arrival order, as in both references. The
// two key spaces do not meet: a session id is below 1<<16, an unsecured key
// at or above it; two initiators whose ids fold to one key share a queue,
// which orders more than needed and loses nothing. ok is false for an
// unsecured message that names no node id and for a datagram too short for
// its header, which are handled concurrently.
//
// barrier is true for a group message, whatever group or key it names: the
// group messages are one stream, handled in arrival order, and a unicast
// message read after one is handled after it (transport/udp ServeOrdered
// says for how long it waits). So a controller that reads right behind a
// group command reads the state the command left (connectedhomeip's
// TC-CLCTRL-7.1 step 7b does). The order is chip's, an effect of its one
// loop and no stated guarantee: HandlePendingIO reads one datagram from a
// socket and hands it on in the same call, down to the command
// (src/inet/UDPEndPointImplSockets.cpp:642-770 at 043d5633), so the group
// command is done before that socket is read again. matter.js begins the
// datagrams of a socket in order, each in a task of its own (#onMessage,
// packages/protocol/src/protocol/ExchangeManager.ts:663-670 at 2fc8945be):
// the group branch around groupSessionFromPacket does not suspend
// (:364-390), the command after it is awaited. Between an IPv4 and an IPv6
// socket neither keeps an order; here one socket serves both.
//
// A node and a controller both key their receive path by it.
func SessionOrderKey(datagram []byte) (key uint32, barrier, ok bool) {
	if len(datagram) < 4 {
		return 0, false, false
	}
	switch SessionType(datagram[3] & secFlagSessionTypeMask) {
	case SessionGroup:
		return 0, true, true
	case SessionUnicast:
	default:
		return 0, false, false
	}
	sid := binary.LittleEndian.Uint16(datagram[1:3])
	if sid != 0 {
		return uint32(sid), false, true
	}
	id, ok := unsecuredInitiatorID(datagram)
	if !ok {
		return 0, false, false
	}
	fold := binary.LittleEndian.Uint32(id[:4]) ^ binary.LittleEndian.Uint32(id[4:])
	return unsecuredOrderKeyBase + fold%(math.MaxUint32-unsecuredOrderKeyBase+1), false, true
}

// unsecuredOrderKeyBase is the lowest order key of an unsecured message,
// above every session id ([SessionOrderKey]).
const unsecuredOrderKeyBase = 1 << 16

// unsecuredInitiatorID is the initiator's node id of an unsecured message,
// its eight wire bytes: its destination node id when it has a 64-bit one,
// else its source node id ([SessionOrderKey]).
func unsecuredInitiatorID(datagram []byte) (id []byte, ok bool) {
	const fixed = 1 + 2 + 1 + 4
	flags := datagram[0]
	off := fixed
	var src []byte
	hasSrc := flags&msgFlagSourcePres != 0
	if hasSrc {
		if len(datagram) < off+8 {
			return nil, false
		}
		src = datagram[off : off+8]
		off += 8
	}
	if DestSize(flags&msgFlagDSizMask) == DestNodeID {
		if len(datagram) < off+8 {
			return nil, false
		}
		return datagram[off : off+8], true
	}
	return src, hasSrc
}

// CheckFixedHeader refuses a header by its first four bytes — Message Flags,
// Session ID, Security Flags. They are in the clear even behind privacy, so a
// receiver can do this before it looks for a key; [UnmarshalHeader] does it
// first of all. Version 0, a session of type Unicast or Group and a data
// message are required, and node and group ids as [ErrGroupSessionHeader],
// [ErrUnsecuredNodeIDs] and [ErrUnicastGroupDestination] have it.
// Mirrors matter.js MessageCodec.decodeFixedHeader
// (packages/protocol/src/codec/MessageCodec.ts:197-259 at 2fc8945be), all
// but one of its rules: a unicast message with the privacy flag, which
// matter.js refuses there (:252-255), is refused by the callers — the
// device's receive path before the header is read
// (bridge/receive.go:180-187, refuseUnicastPrivacy), the client's after it
// (client/exchange/manager.go:1043-1048).
func CheckFixedHeader(buf []byte) error {
	const fixed = 1 + 2 + 1 // flags + session + secflags
	if len(buf) < fixed {
		return fmt.Errorf("%w: need %d bytes, got %d", ErrTruncated, fixed, len(buf))
	}
	flags := buf[0]
	if flags&msgFlagVersionMask != msgFlagVersion0 {
		return fmt.Errorf("%w: flags=0x%02X", ErrUnsupportedVersion, flags)
	}
	sessionID := datatype.SessionID(binary.LittleEndian.Uint16(buf[1:]))
	hasSource := flags&msgFlagSourcePres != 0
	destSize := DestSize(flags & msgFlagDSizMask)
	secFlags := buf[3]
	sessionType := SessionType(secFlags & secFlagSessionTypeMask)
	// Reject unsupported session types and control messages, mirroring
	// matter.js MessageCodec.ts decodeFixedHeader (reject sessionType not
	// in {Unicast, Group}; reject the Control bit — Matter 1.x reserves
	// control messages). Both guards run on the cleartext prefix.
	if sessionType != SessionUnicast && sessionType != SessionGroup {
		return fmt.Errorf("%w: %d", ErrUnsupportedSessionType, sessionType)
	}
	if secFlags&secFlagControl != 0 {
		return ErrControlMessage
	}
	// The cross-field rules of matter.js MessageCodec.ts:233-249 at 2fc8945be
	// (the fixed-header decode), checked before any variable field is read.
	if sessionType == SessionUnicast && destSize == DestGroup {
		return ErrUnicastGroupDestination
	}
	if sessionType == SessionUnicast && sessionID == datatype.UnsecuredSessionID && hasSource == (destSize == DestNodeID) {
		return ErrUnsecuredNodeIDs
	}
	if sessionType == SessionGroup {
		if destSize != DestGroup {
			return fmt.Errorf("%w: no destination group id", ErrGroupSessionHeader)
		}
		if !hasSource {
			return fmt.Errorf("%w: no source node id", ErrGroupSessionHeader)
		}
	}
	return nil
}

// UnmarshalHeader decodes a Matter message header. Returns the
// decoded header and the number of bytes consumed; the caller can
// slice the buffer past that boundary to get the Protocol Header +
// payload.
func UnmarshalHeader(buf []byte) (Header, int, error) {
	const fixed = 1 + 2 + 1 + 4 // flags + session + secflags + counter
	if len(buf) < fixed {
		return Header{}, 0, fmt.Errorf("%w: need %d bytes, got %d", ErrTruncated, fixed, len(buf))
	}
	if err := CheckFixedHeader(buf); err != nil {
		return Header{}, 0, err
	}
	flags := buf[0]
	h := Header{
		SessionID:       datatype.SessionID(binary.LittleEndian.Uint16(buf[1:])),
		MessageCounter:  datatype.MessageCounter(binary.LittleEndian.Uint32(buf[4:])),
		HasSourceNodeID: flags&msgFlagSourcePres != 0,
		DestSize:        DestSize(flags & msgFlagDSizMask),
	}
	secFlags := buf[3]
	h.SessionType = SessionType(secFlags & secFlagSessionTypeMask)
	h.Privacy = secFlags&secFlagPrivacy != 0
	h.HasExtension = secFlags&secFlagExtensions != 0

	pos := fixed
	if h.HasSourceNodeID {
		if len(buf) < pos+8 {
			return Header{}, 0, fmt.Errorf("%w: source node id", ErrTruncated)
		}
		h.SourceNodeID = binary.LittleEndian.Uint64(buf[pos:])
		pos += 8
	}
	switch h.DestSize {
	case DestNone:
		// nothing
	case DestNodeID:
		if len(buf) < pos+8 {
			return Header{}, 0, fmt.Errorf("%w: dest node id", ErrTruncated)
		}
		h.DestNodeID = binary.LittleEndian.Uint64(buf[pos:])
		pos += 8
	case DestGroup:
		if len(buf) < pos+2 {
			return Header{}, 0, fmt.Errorf("%w: dest group", ErrTruncated)
		}
		h.DestGroupID = binary.LittleEndian.Uint16(buf[pos:])
		pos += 2
	default:
		return Header{}, 0, fmt.Errorf("%w: 0b%02b", ErrReservedDestSize, h.DestSize)
	}
	if h.HasExtension {
		ext, n, err := readExtension(buf[pos:], "message extensions")
		if err != nil {
			return Header{}, 0, err
		}
		h.MessageExtension = ext
		pos += n
	}
	// Capture the exact received header bytes for AEAD authentication —
	// see [Header.Raw]. A copy so a later in-place decrypt of the caller's
	// buffer cannot corrupt the AAD.
	h.Raw = append([]byte(nil), buf[:pos]...)
	return h, pos, nil
}

// Exchange Flags bit layout (Core Spec §4.4.3.1).
//
//	Bit 7-5: reserved
//	Bit 4:   V — Vendor (VID present)
//	Bit 3:   SX — Secured Extensions present
//	Bit 2:   R — Reliability bit (peer should ack)
//	Bit 1:   A — Acknowledgement counter present
//	Bit 0:   I — Initiator
const (
	exchFlagInitiator   = 0x01
	exchFlagAck         = 0x02
	exchFlagReliability = 0x04
	exchFlagSecuredExt  = 0x08
	exchFlagVendor      = 0x10
)

// ProtocolHeader is the decoded form of the Matter Protocol Header.
type ProtocolHeader struct {
	Initiator     bool
	NeedsAck      bool
	HasAck        bool
	HasSecuredExt bool
	HasVendorID   bool
	Opcode        uint8
	ExchangeID    datatype.ExchangeID
	ProtocolID    uint16
	VendorID      uint16
	AckCounter    datatype.MessageCounter // valid when HasAck

	// SecuredExtension carries the Secured Extensions block (Core Spec
	// §4.4.3.7) when HasSecuredExt is set. Reserved in Matter 1.x; it sits
	// inside the encrypted payload between the protocol header and the
	// application payload, so it must be consumed to locate the payload.
	SecuredExtension []byte
}

// marshal encodes the protocol header into a fresh byte slice, unchecked:
// the encoder behind [ProtocolHeader.MarshalPayload].
//
// Field order follows Core Spec §4.4.3: exchange flags, protocol opcode,
// exchange id, vendor id (only when the V flag is set), protocol id, ack
// counter (only when the A flag is set). The vendor id precedes the protocol
// id because the two together form the 32-bit protocol identifier
// vendorID*0x10000 + protocolID.
// Mirrors matter.js packages/protocol/src/codec/MessageCodec.ts:encodePayloadHeader.
func (h ProtocolHeader) marshal() []byte {
	buf := make([]byte, 0, 12)
	flags := byte(0)
	if h.Initiator {
		flags |= exchFlagInitiator
	}
	if h.HasAck {
		flags |= exchFlagAck
	}
	if h.NeedsAck {
		flags |= exchFlagReliability
	}
	if h.HasSecuredExt {
		flags |= exchFlagSecuredExt
	}
	if h.HasVendorID {
		flags |= exchFlagVendor
	}
	buf = append(buf, flags, h.Opcode)
	buf = binary.LittleEndian.AppendUint16(buf, uint16(h.ExchangeID))
	if h.HasVendorID {
		buf = binary.LittleEndian.AppendUint16(buf, h.VendorID)
	}
	buf = binary.LittleEndian.AppendUint16(buf, h.ProtocolID)
	if h.HasAck {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(h.AckCounter))
	}
	if h.HasSecuredExt {
		buf = appendExtension(buf, h.SecuredExtension)
	}
	return buf
}

// UnmarshalProtocolHeader decodes a Matter Protocol Header. Returns
// the header and bytes consumed.
//
// The vendor id sits between the exchange id and the protocol id, so a
// V-flagged header needs eight fixed bytes rather than six; both 16-bit
// reads therefore carry their own bounds check.
// Mirrors matter.js packages/protocol/src/codec/MessageCodec.ts:decodePayloadHeader.
func UnmarshalProtocolHeader(buf []byte) (ProtocolHeader, int, error) {
	const base = 1 + 1 + 2 // flags + opcode + exchID
	if len(buf) < base {
		return ProtocolHeader{}, 0, fmt.Errorf("%w: protocol header needs %d bytes, got %d", ErrTruncated, base, len(buf))
	}
	flags := buf[0]
	h := ProtocolHeader{
		Initiator:     flags&exchFlagInitiator != 0,
		NeedsAck:      flags&exchFlagReliability != 0,
		HasAck:        flags&exchFlagAck != 0,
		HasSecuredExt: flags&exchFlagSecuredExt != 0,
		HasVendorID:   flags&exchFlagVendor != 0,
		Opcode:        buf[1],
		ExchangeID:    datatype.ExchangeID(binary.LittleEndian.Uint16(buf[2:])),
	}
	pos := base
	if h.HasVendorID {
		if len(buf) < pos+2 {
			return ProtocolHeader{}, 0, fmt.Errorf("%w: vendor id", ErrTruncated)
		}
		h.VendorID = binary.LittleEndian.Uint16(buf[pos:])
		pos += 2
	}
	if len(buf) < pos+2 {
		return ProtocolHeader{}, 0, fmt.Errorf("%w: protocol id", ErrTruncated)
	}
	h.ProtocolID = binary.LittleEndian.Uint16(buf[pos:])
	pos += 2
	if h.HasAck {
		if len(buf) < pos+4 {
			return ProtocolHeader{}, 0, fmt.Errorf("%w: ack counter", ErrTruncated)
		}
		h.AckCounter = datatype.MessageCounter(binary.LittleEndian.Uint32(buf[pos:]))
		pos += 4
	}
	if h.HasSecuredExt {
		ext, n, err := readExtension(buf[pos:], "secured extensions")
		if err != nil {
			return ProtocolHeader{}, 0, err
		}
		h.SecuredExtension = ext
		pos += n
	}
	return h, pos, nil
}
