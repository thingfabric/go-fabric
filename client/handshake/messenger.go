// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake

import (
	"context"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors of the handshakes.
var (
	// ErrUnexpectedData is a handshake message that is not what the step
	// expects — the wrong message type, a payload that does not decode, a
	// missing field — matter.js UnexpectedDataError / MatterFlowError
	// (SecureChannelMessenger.ts:95-98, :130-137; CaseMessenger.ts:55-58).
	ErrUnexpectedData = errors.New("handshake: unexpected data")

	// ErrPasscodeMismatch is the responder's PASE key confirmation (Pake2
	// cB) not verifying: the passcode is wrong for the device at this
	// address — matter.js PasscodeMismatchError (PaseClient.ts:35-41,
	// thrown at :186-190).
	ErrPasscodeMismatch = errors.New("handshake: PASE key confirmation does not match: the passcode is wrong for this device")
)

// Processing times of the Secure Channel messenger. Mirrors matter.js
// packages/protocol/src/securechannel/SecureChannelMessenger.ts:55
// (EXPECTED_CRYPTO_PROCESSING_TIME = 35 s, the messenger's default) and
// :58 (DEFAULT_NORMAL_PROCESSING_TIME = 2 s, used for the PBKDF
// parameter exchange, PaseMessenger.ts:84-96) at effbe2151.
const (
	ExpectedCryptoProcessingTime = 35 * time.Second
	DefaultNormalProcessingTime  = 2 * time.Second
)

// nextMessage waits for the next message on x and checks it: a
// StatusReport that is not Success is a [*exchange.StatusReportError],
// any other message than want an [ErrUnexpectedData]. Mirrors matter.js
// SecureChannelMessenger.ts:83-100 (nextMessage, throwIfErrorStatusReport).
func nextMessage(ctx context.Context, x *exchange.Exchange, want mrp.SCOpcode, ept time.Duration) (*exchange.Message, error) {
	msg, err := x.Next(ctx, exchange.ReceiveOptions{ExpectedProcessingTime: ept})
	if err != nil {
		return nil, err
	}
	if err := checkStatus(msg); err != nil {
		return nil, err
	}
	if op := mrp.SCOpcode(msg.Opcode); op != want {
		return nil, fmt.Errorf("%w: message type 0x%02X, expected 0x%02X", ErrUnexpectedData, op, want)
	}
	return msg, nil
}

// checkStatus fails on a StatusReport that is not Success.
func checkStatus(msg *exchange.Message) error {
	if msg.ProtocolID != mrp.SecureChannelProtocolID || mrp.SCOpcode(msg.Opcode) != mrp.SCOpcodeStatusReport {
		return nil
	}
	return exchange.CheckStatusReport(msg.Payload)
}

// sendStatus sends a reliable Secure Channel StatusReport — matter.js
// SecureChannelMessenger.ts:170-184, :222-249 at effbe2151 (sendError,
// sendSuccess, #sendStatusReport).
func sendStatus(ctx context.Context, x *exchange.Exchange, general mrp.GeneralStatusCode, code mrp.SecureChannelStatusCode) error {
	report := mrp.StatusReport{General: general, ProtocolID: mrp.SecureChannelProtocolID, Protocol: uint16(code)}
	return send(ctx, x, mrp.SCOpcodeStatusReport, report.Encode(), exchange.SendOptions{})
}

// send sends one Secure Channel message of opcode on x. The exchange
// carries the opcodes of every protocol as the header's uint8; this is the
// one place the handshake's typed opcode becomes that byte.
func send(ctx context.Context, x *exchange.Exchange, opcode mrp.SCOpcode, payload []byte, opts exchange.SendOptions) error {
	return x.Send(ctx, uint8(opcode), payload, opts)
}

// reportsFailureToPeer reports whether a handshake that failed with err
// tells the peer with a StatusReport InvalidParam: not when our last
// message is unacknowledged (the send would be a flow error) and not for
// a network, transient or retransmission-limit error — the peer cannot
// be reached, or it reported the failure itself. Mirrors matter.js
// PaseClient.ts:94-113 and CaseClient.ts:83-99.
func reportsFailureToPeer(x *exchange.Exchange, err error) bool {
	return !x.HasUnackedMessage() &&
		!errors.Is(err, exchange.ErrNetwork) &&
		!errors.Is(err, exchange.ErrTransient) &&
		!errors.Is(err, exchange.ErrRetransmissionLimit)
}
