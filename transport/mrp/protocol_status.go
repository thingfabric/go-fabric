// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp

import (
	"encoding/binary"

	"thingfabric.dev/go-fabric/datatype"
)

// GeneralStatusCode is the general status of a StatusReport, common to
// every protocol. Mirrors matter.js
// packages/types/src/protocol/definitions/general.ts:7-60
// (GeneralStatusCode).
type GeneralStatusCode uint16

// The general status codes. Values as matter.js
// packages/types/src/protocol/definitions/general.ts:7-60.
const (
	GeneralStatusSuccess           GeneralStatusCode = 0
	GeneralStatusFailure           GeneralStatusCode = 1
	GeneralStatusBadPrecondition   GeneralStatusCode = 2
	GeneralStatusOutOfRange        GeneralStatusCode = 3
	GeneralStatusBadRequest        GeneralStatusCode = 4
	GeneralStatusUnsupported       GeneralStatusCode = 5
	GeneralStatusUnexpected        GeneralStatusCode = 6
	GeneralStatusResourceExhausted GeneralStatusCode = 7
	GeneralStatusBusy              GeneralStatusCode = 8
	GeneralStatusTimeout           GeneralStatusCode = 9
	GeneralStatusContinue          GeneralStatusCode = 10
	GeneralStatusAborted           GeneralStatusCode = 11
	GeneralStatusInvalidArgument   GeneralStatusCode = 12
	GeneralStatusNotFound          GeneralStatusCode = 13
	GeneralStatusAlreadyExists     GeneralStatusCode = 14
	GeneralStatusPermissionDenied  GeneralStatusCode = 15
	GeneralStatusDataLoss          GeneralStatusCode = 16
	GeneralStatusMessageTooLarge   GeneralStatusCode = 17
)

// SecureChannelStatusCode is the protocol status of a Secure Channel
// StatusReport. Mirrors matter.js
// packages/types/src/protocol/definitions/secure-channel.ts:65
// (SecureChannelStatusCode).
type SecureChannelStatusCode uint16

// The Secure Channel protocol status codes, each as matter.js
// packages/types/src/protocol/definitions/secure-channel.ts names it.
const (
	// SecureChannelStatusSuccess is Success (secure-channel.ts:67).
	SecureChannelStatusSuccess SecureChannelStatusCode = 0x0000
	// SecureChannelStatusNoSharedTrustRoots is NoSharedTrustRoots (secure-channel.ts:70).
	SecureChannelStatusNoSharedTrustRoots SecureChannelStatusCode = 0x0001
	// SecureChannelStatusInvalidParam is InvalidParam (secure-channel.ts:73).
	SecureChannelStatusInvalidParam SecureChannelStatusCode = 0x0002
	// SecureChannelStatusCloseSession is CloseSession (secure-channel.ts:76): sent with
	// [GeneralStatusSuccess], the only initial StatusReport matter.js
	// accepts (packages/protocol/src/securechannel/SecureChannelProtocol.ts:69-70).
	SecureChannelStatusCloseSession SecureChannelStatusCode = 0x0003
	// SecureChannelStatusBusy is Busy (secure-channel.ts:79).
	SecureChannelStatusBusy SecureChannelStatusCode = 0x0004
	// SecureChannelStatusGeneralError is GeneralError (secure-channel.ts:84).
	SecureChannelStatusGeneralError SecureChannelStatusCode = 0xffff
)

// SCOpcode is a Secure Channel message type, the type of the SCOpcode…
// constants and [StandaloneAckOpcode]. The protocol header carries the
// opcode of every protocol as a byte: a dispatcher converts once where it
// reads or writes that byte.
type SCOpcode uint8

// HandshakeReply is the message a Secure Channel handshake step answers
// with: its opcode and body. The zero value is no reply — opcode 0x00 is
// the message counter synchronisation request, never a handshake's answer.
type HandshakeReply struct {
	Opcode  SCOpcode
	Payload []byte
}

// statusReportFixedSize is the fixed part of a StatusReport body: the
// general code, the protocol id with its vendor and the protocol code.
const statusReportFixedSize = 8

// StatusReport is the body of a StatusReport message of any protocol. It
// mirrors matter.js's one schema for all of them, ProtocolStatusMessage
// (packages/protocol/src/protocol/ProtocolStatusMessage.ts:10-16:
// generalStatus, protocolId, vendorId, protocolStatus, protocolData), of
// which Secure Channel and BDX are instances
// (packages/protocol/src/securechannel/SecureChannelStatusMessageSchema.ts:10-14,
// packages/protocol/src/bdx/schema/BdxStatusMessageSchema.ts:10-14).
// Protocol is the protocol's own code — a [SecureChannelStatusCode] for
// Secure Channel.
type StatusReport struct {
	General    GeneralStatusCode
	ProtocolID uint16
	VendorID   datatype.VendorID
	Protocol   uint16
	// Data is the protocol data, nil when the body carries none.
	Data []byte
}

// Encode is the wire body of r: the little-endian general code, the
// protocol id with the vendor id in its upper 16 bits, the protocol code,
// and the protocol data only when there is some. Mirrors matter.js
// ProtocolStatusMessage.ts:39-48 (encode; the data written only when
// defined and not empty, :44-46).
func (r StatusReport) Encode() []byte {
	out := make([]byte, statusReportFixedSize, statusReportFixedSize+len(r.Data))
	binary.LittleEndian.PutUint16(out[0:2], uint16(r.General))
	binary.LittleEndian.PutUint32(out[2:6], uint32(r.VendorID)<<16|uint32(r.ProtocolID))
	binary.LittleEndian.PutUint16(out[6:8], r.Protocol)
	return append(out, r.Data...)
}

// DecodeStatusReport reads a StatusReport body. Mirrors matter.js
// ProtocolStatusMessage.ts:50-66 (decode: the protocol id is the low 16
// bits, :57, the vendor id the high 16, :58; the rest is the protocol data
// when there is any, :55). ok is false for a body shorter than the fixed 8
// bytes — this module's form of the read past the end that fails matter.js's
// DataReader.
func DecodeStatusReport(body []byte) (r StatusReport, ok bool) {
	if len(body) < statusReportFixedSize {
		return StatusReport{}, false
	}
	v := binary.LittleEndian.Uint32(body[2:6])
	r = StatusReport{
		General:    GeneralStatusCode(binary.LittleEndian.Uint16(body[0:2])),
		ProtocolID: uint16(v & 0xffff),
		VendorID:   datatype.VendorID(v >> 16),
		Protocol:   binary.LittleEndian.Uint16(body[6:8]),
	}
	if len(body) > statusReportFixedSize {
		r.Data = append([]byte(nil), body[statusReportFixedSize:]...)
	}
	return r, true
}
