// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package btp

import "fmt"

// window counts the packets of a session in both directions: what each side
// sent and what the other acknowledged. Packets are numbered in 8 bits, round
// at 256, so the distance between two numbers is their uint8 difference; "none
// yet" is the number before the first. The window does no I/O and has no lock;
// its session guards it.
type window struct {
	size int // never changes
	// sent is the number of our last packet, acked the last of them the peer
	// acknowledged.
	sent, acked uint8
	// received is the number of the peer's last packet, answered the last of
	// them we acknowledged.
	received, answered uint8
}

// newWindow is the state after the handshake. The response is the
// peripheral's packet 0, which the central has yet to acknowledge; the request
// has no number.
func newWindow(role Role, size int) window {
	const none = 255
	if role == RolePeripheral {
		return window{size: size, sent: 0, acked: none, received: none, answered: none}
	}
	return window{size: size, sent: none, acked: none, received: 0, answered: none}
}

// inFlight counts our packets the peer has not acknowledged.
func (w *window) inFlight() int { return int(w.sent - w.acked) }

// owed counts the peer's packets we have not acknowledged.
func (w *window) owed() int { return int(w.received - w.answered) }

// room reports whether a packet may go now. The peer's last place is for one
// with an acknowledgement ([WindowNoAckSendThreshold]), which every packet
// carries when one is owed.
func (w *window) room() bool {
	free := w.size - w.inFlight()
	if w.owed() > 0 {
		return free > 0
	}
	return free > WindowNoAckSendThreshold
}

// low reports whether the peer is about to run out of places for its own
// packets ([ImmediateAckWindowThreshold]).
func (w *window) low() bool { return w.size-w.owed() <= ImmediateAckWindowThreshold }

// next numbers a packet of ours and gives it the acknowledgement that is owed,
// nil when none is.
func (w *window) next() (seq uint8, ack *uint8) {
	if w.owed() > 0 {
		n := w.received
		w.answered, ack = n, &n
	}
	w.sent++
	return w.sent, ack
}

// receive takes the number of a packet of the peer's, which must be the next.
func (w *window) receive(seq uint8) error {
	if seq != w.received+1 {
		return protocolError("a sequence number out of order")
	}
	w.received = seq
	return nil
}

// acknowledge takes an acknowledgement of the peer's. It must name a packet in
// flight. One that repeats the last is refused too, as connectedhomeip does
// (src/ble/BtpEngine.cpp:142-162 and src/ble/BtpEngine.cpp:169 at 043d5633);
// matter.js accepts it (packages/protocol/src/ble/BtpSessionHandler.ts:310-327
// at effbe2151; review II, R2-P3-ble-03).
func (w *window) acknowledge(ack uint8) error {
	if n := int(ack - w.acked); n == 0 || n > w.inFlight() {
		return protocolError(fmt.Sprintf("ack of %d, %d packets up to %d are in flight", ack, w.inFlight(), w.sent))
	}
	w.acked = ack
	return nil
}
