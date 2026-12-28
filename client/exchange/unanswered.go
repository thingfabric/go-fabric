// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package exchange

import "slices"

// OnRetransmission registers fn, which runs each time a message of the session
// is sent again for want of its acknowledgement, and returns the function that
// removes it. It runs on the exchange's timer goroutine, outside every lock of
// this package, and must not block; a panic is logged as [Session.OnRouteChanged]
// says.
func (s *Session) OnRetransmission(fn func()) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return s.retransmission.Add(func(struct{}) { fn() })
}

// unansweredRetransmissions is how often a message is sent again before
// [Session.Unanswered] counts it: one lost datagram is nothing unusual.
const unansweredRetransmissions = 2

// Unanswered reports whether a message of the session waits for its
// acknowledgement now and was sent again twice for want of it. A message to an
// address of its exchange's own ([Options].AddressOverride) does not count: it
// says nothing about the session's.
func (s *Session) Unanswered() bool {
	return slices.ContainsFunc(s.liveExchanges(), (*Exchange).unanswered)
}

// retransmitted tells the observers that a message of the session goes out
// again.
func (s *Session) retransmitted() {
	s.retransmission.Emit(s.m.log, "matter.controller.exchange.observer_panic", "retransmission", struct{}{})
}

// RetransmitPending sends every message of the session that waits for its
// acknowledgement once more, now and not on its schedule: after [Session.SetRoute]
// the peer gets it at the address it answers at. A message whose transmissions
// are spent gets this one more. One whose exchange has an address of its own,
// or whose transmission is in flight, is left alone.
func (s *Session) RetransmitPending() {
	for _, x := range s.liveExchanges() {
		x.retransmitNow()
	}
}

// retransmitNow is [Session.RetransmitPending] for x. During the final wait the
// counter is put back by one, so the transmission is within the budget and the
// final wait follows it again.
func (x *Exchange) retransmitNow() {
	x.mu.Lock()
	p := x.sentToAck
	if p == nil || !x.retransArmed || x.addressOverride.IsValid() || x.closed || (x.initiator && x.closing) {
		x.mu.Unlock()
		return
	}
	if x.budgetSpentLocked(x.retransCount + 1) {
		if x.retransCount == 0 || x.budgetSpentLocked(x.retransCount) {
			x.mu.Unlock()
			return
		}
		x.retransCount--
	}
	x.stopRetransTimerLocked()
	ept, gen := x.expectedProcessingTimeLocked(), x.retransGen
	x.mu.Unlock()
	x.retransmit(p, ept, gen)
}

// unanswered is [Session.Unanswered] for x.
func (x *Exchange) unanswered() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	p := x.sentToAck
	return p != nil && x.retransmitsLocked(p) && x.retransCount >= unansweredRetransmissions && !x.addressOverride.IsValid()
}
