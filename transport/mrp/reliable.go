// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp

// UsesMRP reports whether the Message Reliability Protocol runs for a
// session's exchanges. It does when the session type supports MRP and
// its channel is not reliable by itself. Mirrors matter.js
// packages/protocol/src/session/Session.ts:355-356
// (`usesMrp = supportsMRP && !channel?.isReliable`); supportsMRP is true
// for secure and unsecured unicast sessions (NodeSession.ts:60,
// UnsecuredSession.ts:23) and false for group sessions
// (GroupSession.ts:74).
//
// When it is false — a session over TCP — matter.js's MessageExchange
// drops every MRP mechanism:
//
//   - an inbound message's R flag is ignored, so no acknowledgement is
//     owed (MessageExchange.ts:448-452);
//   - an outbound message does not set the R flag
//     (MessageExchange.ts:665);
//   - no acknowledgement is piggybacked on an outbound message
//     (MessageExchange.ts:685-691);
//   - no standalone acknowledgement is sent (MessageExchange.ts:671-673,
//     :872-874);
//   - no retransmission timer is armed (MessageExchange.ts:757).
//
// Message counters and the secure-channel processing are unchanged.
func UsesMRP(supportsMRP, reliableChannel bool) bool {
	return supportsMRP && !reliableChannel
}
