// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/transport/message"
)

// imGateAction is the pre-dispatch routing decision for an inbound IM
// message, computed from opcode + session type alone — no Bridge state,
// so it is table-testable in isolation.
type imGateAction int

const (
	imGateProceed            imGateAction = iota // decode + dispatch
	imGateAbsorbStatusResp                       // StatusResponse: MRP ack, no dispatch
	imGateRejectUnsupported                      // non-request opcode
	imGateRejectGroupSession                     // Read/Subscribe/Timed over a group session (§8.2.4)
	imGateDropUnsecured                          // any IM message on the unsecured session 0
)

// classifyIMOpcode returns the pre-dispatch routing decision for an
// inbound IM message based on the opcode and session type alone.
//
// Group-session reject guard. Matter §8.2.4: only Write- and
// Invoke-Requests are valid over Secure Group sessions; Read,
// Subscribe, and Timed requests are unicast-only and are dropped
// without a reply.
//
// Mirrors matter.js packages/protocol/src/interaction/
// InteractionMessenger.ts:368-372, :397-401, :415-419 at effbe2151 —
// ReadRequest / SubscribeRequest / TimedRequest each throw a
// StatusResponseError(InvalidAction, "<op> is not supported in
// group sessions"), and the status is sent only
// `if (!isGroupSession)` (:472-474). Without this guard, a malicious
// group sender could enumerate the bridge's attribute tree via a
// single multicast Read.
//
// Secure-session guard. The Interaction Model runs on secure sessions
// only: an IM message on the unsecured session (unicast session type,
// session id 0) is dropped before decode — no exchange, no reply beyond
// the MRP standalone ack. Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:161
// (`requiresSecureSession = true`) and
// packages/protocol/src/protocol/ExchangeManager.ts at effbe2151, which logs
// "Ignore … not matching the security requirements" for a handler whose
// requiresSecureSession differs from session.isSecure (:442-454) and hands it
// to no handler: it opens an exchange only to acknowledge it when it asks for
// that (:456-461, :490-500).
func classifyIMOpcode(opcode uint8, sessionType message.SessionType, sessionID datatype.SessionID) imGateAction {
	if sessionType == message.SessionUnicast && sessionID == 0 {
		return imGateDropUnsecured
	}
	if opcode == im.OpcodeStatusResponse {
		return imGateAbsorbStatusResp
	}
	if !im.IsRequestOpcode(opcode) {
		return imGateRejectUnsupported
	}
	if sessionType == message.SessionGroup {
		switch opcode {
		case im.OpcodeReadRequest, im.OpcodeSubscribeRequest, im.OpcodeTimedRequest:
			return imGateRejectGroupSession
		}
	}
	return imGateProceed
}
