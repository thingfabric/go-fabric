// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package exchange

import (
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors of the exchange layer. The classes follow matter.js
// packages/protocol/src/peer/PeerCommunicationError.ts and
// packages/protocol/src/protocol/errors.ts at effbe2151; a caller tests
// them with errors.Is.
var (
	// ErrTransient is the class of every error after which the peer may
	// still be present but cannot be reached right now — matter.js
	// TransientPeerCommunicationError (PeerCommunicationError.ts:19).
	// [PeerUnresponsiveError], [PeerMessageMissingError] and
	// [StatusReportError] are transient.
	ErrTransient = errors.New("exchange: transient peer communication error")

	// ErrNetwork wraps a failure of the socket to send — matter.js
	// NetworkError.
	ErrNetwork = errors.New("exchange: network error")

	// ErrRetransmissionLimit is matter.js RetransmissionLimitReachedError
	// (packages/protocol/src/protocol/errors.ts:17, deprecated there and thrown by no exchange at
	// effbe2151). It is kept so the handshakes' "do not report an error to
	// a peer we cannot reach" rule names the same three classes matter.js
	// names (PaseClient.ts:101, CaseClient.ts:91).
	ErrRetransmissionLimit = errors.New("exchange: retransmission limit reached")

	// ErrFlow is a call the exchange's state forbids — a second send
	// while the previous message is unacknowledged (MessageExchange.ts:715-719
	// at effbe2151), a message that fails to acknowledge our pending one
	// (:534-547) — matter.js MatterFlowError.
	ErrFlow = errors.New("exchange: flow error")

	// ErrExchangeClosed is returned by a call on a closed exchange
	// (MessageExchange.ts:649-651, ClosedError).
	ErrExchangeClosed = errors.New("exchange: exchange closed")

	// ErrSessionClosed is returned by a call on a closed session
	// (matter.js SessionClosedError, protocol/errors.ts:49).
	ErrSessionClosed = errors.New("exchange: session closed")

	// ErrUnexpectedMessage is a reply the exchange did not expect — an
	// ack-only send answered with data (MessageExchange.ts:875-877).
	ErrUnexpectedMessage = errors.New("exchange: unexpected message")

	// ErrMessageTooLarge is a message above the TCP limit of its session —
	// the peer's announced MAX_TCP_MESSAGE_SIZE under the channel's own —
	// refused instead of sent: the peer would close the connection, which
	// ends every exchange on it. Not transient: the caller splits the
	// message by [Session.MaxPayloadSize]. Mirrors matter.js
	// MessageTooLargeError (packages/protocol/src/protocol/errors.ts:32-38
	// at effbe2151), thrown by MessageChannel.ts:106-112.
	ErrMessageTooLarge = errors.New("exchange: message exceeds the TCP limit")

	// ErrReceiveAborted ends an [Exchange.Next] whose
	// [ReceiveOptions].Abort closed: no verdict on the peer.
	ErrReceiveAborted = errors.New("exchange: receive aborted")

	// ErrNoSessionID is returned when every session id is taken and no
	// session can be closed to free one (SessionManager.ts:613-616).
	ErrNoSessionID = errors.New("exchange: no session id available")
)

// UnexpectedMessageError is the message that answered a send expecting an
// acknowledgement only — matter.js UnexpectedMessageError
// (protocol/errors.ts:22-30) with its receivedMessage, thrown at
// MessageExchange.ts:875-877, which InteractionMessenger.ts:846-851
// inspects. It matches [ErrUnexpectedMessage].
type UnexpectedMessageError struct {
	Message *Message
}

func (e *UnexpectedMessageError) Error() string {
	return fmt.Sprintf("%v: expected an ack only, got protocol 0x%04X opcode 0x%02X", ErrUnexpectedMessage, e.Message.ProtocolID, e.Message.Opcode)
}

// Is makes the error match [ErrUnexpectedMessage].
func (e *UnexpectedMessageError) Is(target error) bool { return target == ErrUnexpectedMessage }

// PeerUnresponsiveError is a reliable message the peer never acknowledged
// within MaxTransmissions transmissions and the final wait — matter.js
// PeerAckMissingError, a PeerUnresponsiveError
// (PeerCommunicationError.ts:63-67 at effbe2151), raised by
// MessageExchange.ts:818.
type PeerUnresponsiveError struct {
	// Waited is how long the exchange waited for the acknowledgement.
	Waited time.Duration
}

func (e *PeerUnresponsiveError) Error() string {
	return fmt.Sprintf("exchange: peer is no longer responding (timed out after %s)", e.Waited)
}

// Is makes the error match [ErrTransient].
func (e *PeerUnresponsiveError) Is(target error) bool { return target == ErrTransient }

// PeerMessageMissingError is an expected message that did not arrive on
// the exchange before the timeout — matter.js PeerMessageMissingError
// (PeerCommunicationError.ts:55), raised by MessageExchange.ts:914-916.
type PeerMessageMissingError struct {
	// Timeout is the wait that expired.
	Timeout time.Duration
}

func (e *PeerMessageMissingError) Error() string {
	return fmt.Sprintf("exchange: expected message missing after %s", e.Timeout)
}

// Is makes the error match [ErrTransient] and a [*PeerUnresponsiveError]
// target, as the matter.js class extends PeerUnresponsiveError.
func (e *PeerMessageMissingError) Is(target error) bool {
	if target == ErrTransient {
		return true
	}
	_, ok := target.(*PeerUnresponsiveError)
	return ok
}

// PeerInitiatedCloseError is the cause a session ends with when the peer
// closed it with a CloseSession StatusReport — matter.js
// PeerInitiatedCloseError (PeerCommunicationError.ts:81-85), raised by
// NodeSession.handlePeerClose (NodeSession.ts:406-410). It is transient.
type PeerInitiatedCloseError struct{}

func (*PeerInitiatedCloseError) Error() string { return "exchange: session ended by peer" }

// Is makes the error match [ErrTransient].
func (*PeerInitiatedCloseError) Is(target error) bool { return target == ErrTransient }

// StatusReportError is a StatusReport the peer answered with that is not
// Success — matter.js ChannelStatusResponseError
// (SecureChannelMessenger.ts:32-52, thrown at :251-276). It is transient.
type StatusReportError struct {
	Report mrp.StatusReport
}

func (e *StatusReportError) Error() string {
	return fmt.Sprintf("exchange: peer status report general 0x%04X protocol 0x%08X code 0x%04X",
		uint16(e.Report.General), uint32(e.Report.VendorID)<<16|uint32(e.Report.ProtocolID), e.Report.Protocol)
}

// Is makes the error match [ErrTransient].
func (e *StatusReportError) Is(target error) bool { return target == ErrTransient }

// CheckStatusReport returns a [*StatusReportError] unless payload is a
// StatusReport with general code Success and protocol code Success
// (SESSION_ESTABLISHMENT_SUCCESS) — SecureChannelMessenger.ts:251-276
// throwIfErrorStatusReport. A body too short to decode is an
// [ErrUnexpectedMessage].
func CheckStatusReport(payload []byte) error {
	r, ok := mrp.DecodeStatusReport(payload)
	if !ok {
		return fmt.Errorf("%w: StatusReport body of %d bytes", ErrUnexpectedMessage, len(payload))
	}
	if r.General != mrp.GeneralStatusSuccess || mrp.SecureChannelStatusCode(r.Protocol) != mrp.SecureChannelStatusSuccess {
		return &StatusReportError{Report: r}
	}
	return nil
}
