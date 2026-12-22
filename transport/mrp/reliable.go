// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp

// UsesMRP reports whether the Message Reliability Protocol runs for a
// session's exchanges. It does when the session type supports MRP and
// its channel is not reliable by itself. Mirrors matter.js
// packages/protocol/src/session/Session.ts:368-370 at effbe2151
// (`usesMrp = supportsMRP && !channel?.isReliable`); supportsMRP is true
// for secure and unsecured unicast sessions (NodeSession.ts:62,
// UnsecuredSession.ts:29) and false for group sessions
// (GroupSession.ts:115).
//
// When it is false — a session over TCP — matter.js's MessageExchange
// drops every MRP mechanism:
//
//   - an inbound message's R flag is ignored, so no acknowledgement is
//     owed (MessageExchange.ts:493-496);
//   - an outbound message does not set the R flag
//     (MessageExchange.ts:706);
//   - no acknowledgement is piggybacked on an outbound message
//     (MessageExchange.ts:725-732);
//   - no standalone acknowledgement is sent (MessageExchange.ts:712-714,
//     :927-929);
//   - no retransmission timer is armed (MessageExchange.ts:799).
//
// Message counters and the secure-channel processing are unchanged.
func UsesMRP(supportsMRP, reliableChannel bool) bool {
	return supportsMRP && !reliableChannel
}
