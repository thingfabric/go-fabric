// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"net"
	"testing"
	"time"
)

// TestOutboundReliable_TickSendsWithoutTheLock pins G1-16 (ADR 0026 P6):
// Tick sends with the tracker's lock released — an Ack that arrives while
// the socket writes (here: from inside send) is taken at once — and an
// entry acknowledged after the sweep picked it is not retransmitted.
func TestOutboundReliable_TickSendsWithoutTheLock(t *testing.T) {
	t.Parallel()
	tr := newOutboundReliableTracker(nil, nil)
	dest := udpRoute{&net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 5151}}
	now := time.Unix(0, 0)
	tr.Track(7, 0, 0, []byte{0xAA}, dest, now)
	tr.Track(8, 0, 0, []byte{0xBB}, dest, now)

	var sent []byte
	send := func(_ peerRoute, payload []byte) error {
		sent = append(sent, payload[0])
		// Tick sends with the lock released: the tracker's lock is free
		// here. Under the lock TryLock fails — a deterministic signal,
		// where an Ack taken here would deadlock.
		if !tr.mu.TryLock() {
			t.Error("Tick holds the tracker's lock while it sends")
			return nil
		}
		tr.mu.Unlock()
		// The Ack of both messages lands while the first resend is on
		// the socket.
		tr.Ack(0, 7)
		tr.Ack(0, 8)
		return nil
	}
	tr.Tick(now.Add(time.Second), send)
	if len(sent) != 1 {
		t.Fatalf("resent %x, want only the first: the second was acknowledged before its turn", sent)
	}
	if tr.Pending() != 0 {
		t.Fatalf("%d entries pending after both Acks", tr.Pending())
	}
}
