// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bdx

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// Error is a BDX failure carrying the status code a StatusReport reports it
// with. A transfer that ends in an Error sends that StatusReport to the peer
// unless the session is closed already, and records how far it came. A
// closed session sends nothing: matter.js calls sendError only `if
// (!this.#isClosed)` — "A closed session has no peer left to tell"
// (BdxSession.ts:192-198 at effbe2151) — and this session sends no status
// once its context is closed.
//
// Mirrors matter.js packages/protocol/src/bdx/BdxError.ts:11-28.
type Error struct {
	Code StatusCode
	Msg  string
	// BytesTransferred and TotalBytesLength are filled in by the session
	// when the transfer fails (BdxSession.ts:200-201 at effbe2151);
	// TotalBytesLength is nil while the size is unknown.
	BytesTransferred uint64
	TotalBytesLength *uint64

	// of is the Error this one annotates ([annotate]), nil for an
	// original; errors.Is matches an annotated copy to its original.
	of *Error
}

// annotate is err with how far the transfer came recorded on its BDX
// Error (BdxSession.ts:200-201 at effbe2151), nil be when err carries
// none. matter.js writes the counts onto the error it caught; here that
// Error may be the reason a caller handed [Messenger.Cancel] or
// [ServerSession.Cancel], which [Messenger.CancelReason] hands out again,
// so it is never written: the counts go on a copy, which matches the
// original under [errors.Is] — the responder still tells its own cancel
// from a failure — and which [errors.As] finds first.
func annotate(err error, be *Error, transferred uint64, length *uint64) error {
	if be == nil {
		return err
	}
	c := *be
	c.BytesTransferred, c.TotalBytesLength = transferred, length
	if c.of == nil {
		c.of = be
	}
	if err == error(be) { //nolint:errorlint // the identity decides whether err is be itself or wraps it
		return &c
	}
	return &annotated{err: err, be: &c}
}

// annotated is an error that wraps a BDX Error: its message, with the
// annotated copy of that Error found first.
type annotated struct {
	err error
	be  *Error
}

func (a *annotated) Error() string   { return a.err.Error() }
func (a *annotated) Unwrap() []error { return []error{a.be, a.err} }

func newError(code StatusCode, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string {
	return fmt.Sprintf("BDX error %s(%d): %s", e.Code, uint16(e.Code), e.Msg)
}

// Is makes an Error with [StatusUnexpectedMessage] match
// [ErrUnexpectedMessage], the sentinel a caller tests a message of an
// unexpected type with.
func (e *Error) Is(target error) bool {
	if o, ok := target.(*Error); ok && e.of != nil && o == e.of { //nolint:errorlint // identity of the annotated original
		return true
	}
	return target == ErrUnexpectedMessage && e.Code == StatusUnexpectedMessage
}

// String names the status code as matter.js does.
func (c StatusCode) String() string {
	switch c {
	case StatusSuccess:
		return "Success"
	case StatusLengthTooLarge:
		return "LengthTooLarge"
	case StatusLengthTooShort:
		return "LengthTooShort"
	case StatusLengthMismatch:
		return "LengthMismatch"
	case StatusLengthRequired:
		return "LengthRequired"
	case StatusBadMessageContent:
		return "BadMessageContent"
	case StatusBadBlockCounter:
		return "BadBlockCounter"
	case StatusUnexpectedMessage:
		return "UnexpectedMessage"
	case StatusResponderBusy:
		return "ResponderBusy"
	case StatusTransferFailedUnknownError:
		return "TransferFailedUnknownError"
	case StatusTransferMethodNotSupported:
		return "TransferMethodNotSupported"
	case StatusFileDesignatorUnknown:
		return "FileDesignatorUnknown"
	case StatusStartOffsetNotSupported:
		return "StartOffsetNotSupported"
	case StatusVersionNotSupported:
		return "VersionNotSupported"
	case StatusUnknown:
		return "Unknown"
	case StatusGeneralError:
		return "GeneralError"
	}
	return fmt.Sprintf("0x%x", uint16(c))
}

// StatusResponseError is a failure StatusReport the peer sent.
//
// Mirrors matter.js BdxError.ts:31-41 (BdxStatusResponseError).
type StatusResponseError struct {
	GeneralStatus  mrp.GeneralStatusCode
	ProtocolStatus StatusCode
	Msg            string
}

func (e *StatusResponseError) Error() string {
	return fmt.Sprintf("(general %d / %s (%d)) %s", e.GeneralStatus, e.ProtocolStatus, uint16(e.ProtocolStatus), e.Msg)
}

// AsError returns the *Error in err's chain.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// Secure Channel framing of a StatusReport: protocol 0, opcode 0x40. A BDX
// exchange sends its StatusReport on the Secure Channel protocol, as every
// matter.js exchange does (MessageExchange.ts:711: `isStandaloneAck ||
// isStatusReport ? SECURE_CHANNEL_PROTOCOL_ID : this.#protocolId`).
const (
	SecureChannelProtocolID uint16 = 0
	OpcodeStatusReport      uint8  = 0x40
)

// statusReport is the StatusReport a BDX transfer sends: the BDX protocol
// id and code, no protocol data. Mirrors matter.js
// schema/BdxStatusMessageSchema.ts:10-14 (an instance of the one
// ProtocolStatusMessage schema for BDX_PROTOCOL_ID that allows no
// protocol-specific data), encoded by [mrp.StatusReport.Encode].
func statusReport(general mrp.GeneralStatusCode, code StatusCode) mrp.StatusReport {
	return mrp.StatusReport{General: general, ProtocolID: ProtocolID, Protocol: uint16(code)}
}
