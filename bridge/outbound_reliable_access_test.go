// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// The tests' short forms of the outbound tracker's calls.

// newTestTracker is a tracker on its own.
func newTestTracker(baseInterval func(datatype.SessionID, time.Time) time.Duration, clk clock.Clock) *outboundReliableTracker {
	return newOutboundReliableTracker(outboundConfig{clock: clk, baseInterval: baseInterval})
}

// Track tracks a message of an exchange the peer opened; session 0 is a
// handshake whose initiator has the node id 0.
func (t *outboundReliableTracker) Track(counter datatype.MessageCounter, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, datagram []byte, dest peerRoute, now time.Time) {
	if err := t.TrackOnExchange(counter, sessionID, exchangeID, false, datagram, dest, now); err != nil {
		panic(err)
	}
}

func (t *outboundReliableTracker) TrackOnExchange(counter datatype.MessageCounter, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, datagram []byte, dest peerRoute, now time.Time) error {
	return t.trackKickable(counter, sessionID, exchangeID, initiator, datagram, dest, now, 0, nil)
}

func (t *outboundReliableTracker) trackKickable(counter datatype.MessageCounter, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, datagram []byte, dest peerRoute, now time.Time, margin time.Duration, kick *exchangeKick) error {
	return t.track(outboundMessage{
		exchange: mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator},
		counter:  counter, datagram: datagram, dest: dest, margin: margin, kick: kick,
	}, now)
}

func (t *outboundReliableTracker) trackUnsecured(counter datatype.MessageCounter, key HandshakeKey, datagram []byte, dest peerRoute, now time.Time, peer *handshakePeerTiming) {
	_ = t.track(handshakeMessage(key, counter, datagram, dest, peer), now)
}

// Ack acknowledges the message wherever it waits.
func (t *outboundReliableTracker) Ack(sessionID datatype.SessionID, acked datatype.MessageCounter) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.findLocked(sessionID, acked)
	if p == nil {
		return false
	}
	t.acknowledgedLocked(p)
	return true
}

func (t *outboundReliableTracker) isPending(sessionID datatype.SessionID, counter datatype.MessageCounter) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.findLocked(sessionID, counter) != nil
}

// Pending counts the messages that wait.
func (t *outboundReliableTracker) Pending() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entriesLocked())
}

// entriesLocked is every message that waits, sessions in no order.
func (t *outboundReliableTracker) entriesLocked() []*outboundEntry {
	var out []*outboundEntry
	for _, open := range t.bySession {
		out = append(out, open...)
	}
	return out
}

// awaited reports whether a sender waits for a message's acknowledgement
// ([outboundReliableTracker.waitExchangeFree]).
func (t *outboundReliableTracker) awaited() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.ContainsFunc(t.entriesLocked(), func(p *outboundEntry) bool { return p.freed != nil })
}
