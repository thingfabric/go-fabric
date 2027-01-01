// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"

	"thingfabric.dev/go-fabric/internal/sessionturn"
)

// A session's messages are handled in the order they arrive. The UDP
// listener used to give every datagram its own goroutine from the start,
// so two messages of one session could be handled in either order: a Read
// sent 6 ms behind an Invoke reported state from before the command
// (TC-IDM-1.2 step 7, about one run in four), and a StatusResponse acking
// report chunk N could be processed after chunk N+1 had already gone out
// with a stale piggybacked acknowledgement, which chip-tool drops ("Dropping
// message without piggyback ack when we are waiting for an ack") — the
// chunked read then stalled until the client's ReadClient timed out
// (TC-BINFO-2.1, the PICS generation's wildcard read). matter.js handles a
// session's messages in arrival order on its event loop
// (ExchangeManager #receiveMessage), chip on its device loop.
//
// The listener now keeps the datagrams of one unicast session in a queue
// (transport/udp ServeOrdered, keyed by message.SessionOrderKey — the
// controller keys its socket the same way) and hands them over one at a
// time. A handler that sends and then waits for the peer's answer on the
// same session —
// a chunked report waiting for its StatusResponse, the subscription priming
// loop — releases its turn first (internal/sessionturn.Leave), so the answer it
// waits for is not queued behind it. A command or write that does not come back
// has its turn taken (endpoint/overdue_call.go). Unsecured messages (the PASE / CASE
// handshakes, session id 0) are queued by the node id of their initiator,
// so one initiator's counters reach its unsecured window in arrival order
// (message.SessionOrderKey).
//
// Group messages are one queue of their own, whatever their group, so the
// second copy of one is looked at after the first was handled
// ([Bridge.dispatch]). A unicast message read after a group message is
// handled after it: while the two ran independently, a Read sent 3 ms behind
// a group command was answered with the state before the command
// (TC-CLCTRL-7.1 step 7b). The wait is bounded in the listener, and a group message waits for no unicast
// one, so a handler that waits for its peer delays no group command.

// The turn travels in the dispatch context (internal/sessionturn.With); a
// cluster server's handler that waits for something other than the
// session's next message releases it the same way (a held WebRTC signal,
// cluster/camera Requestor.HoldUnknownSignals).

// handleOrderedDatagram is the ordered listener's handler: the dispatch
// context carries the release of the session's turn.
func (b *Bridge) handleOrderedDatagram(buf []byte, src *net.UDPAddr, release func()) {
	ctx := sessionturn.With(b.handlerContext(), release)
	_ = b.receive(ctx, buf, b.udpConn(src))
}
