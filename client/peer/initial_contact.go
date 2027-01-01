// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"errors"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// transmissionsPerRefresh is how often a fresh Sigma1 is sent. One of them
// may get lost, and an answer that is slow to come still finds its exchange
// open. The value is matter.js's
// (packages/protocol/src/peer/InitialContactSchedule.ts:18 at 2fc8945be).
const transmissionsPerRefresh = 3

// contactOutcome is what a failed attempt ([contactAttempt.fail]) means for
// the address. The empty outcome is a failure to be handled as one; after the
// others the next attempt begins at once.
type contactOutcome string

const (
	// contactSwitched: the first Sigma1 brought no answer; from now on fresh
	// ones are sent.
	contactSwitched contactOutcome = "switched"
	// contactRefreshed: a fresh Sigma1 brought no answer; another follows.
	contactRefreshed contactOutcome = "refreshed"
	// contactRestarted: a kick had begun the schedule anew before the attempt
	// failed.
	contactRestarted contactOutcome = "restarted"
)

// kickBlock is what keeps a kick from restarting an attempt.
type kickBlock string

const (
	// kickAllowed: nothing keeps the kick from it.
	kickAllowed kickBlock = ""
	// kickBlockedEnded: the attempt is over.
	kickBlockedEnded kickBlock = "ended"
	// kickBlockedAnswered: the peer has answered.
	kickBlockedAnswered kickBlock = "answered"
	// kickBlockedRetransmissions: Sigma1 was sent too few times to give up on
	// it.
	kickBlockedRetransmissions kickBlock = "retransmissions"
	// kickBlockedSaving: the next transmission is near, a restart saves too
	// little.
	kickBlockedSaving kickBlock = "saving"
)

// sigma1Sending is how the Sigma1 of one attempt is sent, as
// handshake.CASEOptions takes it.
type sigma1Sending struct {
	isRefresh                 bool // a fresh Sigma1 after one that nobody acknowledged
	maxTransmissions          int  // MaxInitialRetransmissions; -1 is unlimited
	maxRetransmissionTime     time.Duration
	initialRetransmissionTime time.Duration
	retransmissionTimeLimit   time.Duration
	backoffOffset             int // the transmissions of the attempts before
}

// sendingAfter is how Sigma1 is sent to an address that has left sent
// transmissions unacknowledged: the first one is repeated by MRP for as long
// as MaxDelayBetweenInitialContactRetries, and at least as often as MRP
// repeats any; a fresh one is sent transmissionsPerRefresh times, with pauses
// that go on growing from where they were. isDelayedFallback begins with the
// longest pause.
func (t Timing) sendingAfter(sent int, isDelayedFallback bool) sigma1Sending {
	longest := t.MaxDelayBetweenInitialContactRetries
	how := sigma1Sending{maxTransmissions: -1, maxRetransmissionTime: longest, retransmissionTimeLimit: longest}
	if sent > 0 {
		how = sigma1Sending{isRefresh: true, maxTransmissions: transmissionsPerRefresh, maxRetransmissionTime: longest, backoffOffset: sent}
	}
	if isDelayedFallback {
		how.initialRetransmissionTime = longest
	}
	return how
}

// initialContactSchedule decides how Sigma1 is sent to one address, over all
// the handshakes a connection begins there; each is a [contactAttempt]. What
// it remembers between two of them is how many transmissions the address has
// left unacknowledged ([Timing.sendingAfter]).
//
// A fresh message gets through where something on the way drops repetitions of
// one it has seen. An attempt that ends in anything but silence — an answer,
// another error, a kick, the end of the process — sets the count to 0: the
// peer was there, or somebody has reason to think so.
//
// When Sigma1 is repeated and when made anew is matter.js's
// (packages/protocol/src/peer/InitialContactSchedule.ts:40-177 at 2fc8945be).
type initialContactSchedule struct {
	timing Timing
	// onUnresponsive is told once per count that Sigma1 was repeated more
	// often than MRP repeats a message.
	onUnresponsive func()

	// mu guards the schedule and its attempts.
	mu             sync.Mutex
	unacknowledged int
	unresponsive   bool // told
	open           *contactAttempt
}

func newInitialContactSchedule(timing Timing, onUnresponsive func()) *initialContactSchedule {
	return &initialContactSchedule{timing: timing, onUnresponsive: onUnresponsive}
}

// errAttemptOpen is an attempt begun before the last one was over: a fault of
// this package.
var errAttemptOpen = errors.New("peer: a contact attempt began before the last one was over")

// begin opens the next attempt. One that is still open is an error
// ([errAttemptOpen]).
func (s *initialContactSchedule) begin(isDelayedFallback bool) (*contactAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open != nil {
		return nil, errAttemptOpen
	}
	s.open = &contactAttempt{s: s, sigma1Sending: s.timing.sendingAfter(s.unacknowledged, isDelayedFallback)}
	return s.open, nil
}

// contactAttempt is one handshake of an [initialContactSchedule]. The
// exchange tells it what is sent (onSend) and that the peer has answered
// (onReceive). It is over with the first call of fail, restart or dispose;
// the others then change nothing.
type contactAttempt struct {
	s *initialContactSchedule
	sigma1Sending

	retransmissions int
	answered        bool
	kicked          bool // restart ended it
}

// endLocked ends the attempt, with unacknowledged as what the next one knows
// of the address. It reports whether that was still to do.
func (a *contactAttempt) endLocked(unacknowledged int) bool {
	s := a.s
	if s.open != a {
		return false
	}
	s.open, s.unacknowledged = nil, unacknowledged
	if unacknowledged == 0 {
		s.unresponsive = false
	}
	return true
}

// onSend takes note of a transmission of Sigma1. What is sent once the peer
// has answered belongs to the handshake and does not count.
func (a *contactAttempt) onSend(retransmission int) {
	s := a.s
	s.mu.Lock()
	tell := false
	if s.open == a && !a.answered {
		a.retransmissions = retransmission
		tell = !s.unresponsive && a.backoffOffset+retransmission > exchange.MaxTransmissions
		s.unresponsive = s.unresponsive || tell
	}
	s.mu.Unlock()
	if tell && s.onUnresponsive != nil {
		s.onUnresponsive()
	}
}

// onReceive takes note that the peer is there.
func (a *contactAttempt) onReceive() {
	a.s.mu.Lock()
	a.answered = true
	a.s.mu.Unlock()
}

// kickBlocker is what keeps a kick from restarting the attempt, in the order of
// InitialContactSchedule.ts:112-127; it changes nothing. saving is how much sooner Sigma1 would go out again after a
// restart at the first pause. With restartIsDelayedFallback the restarted
// attempt would begin at the longest pause, which takes that much off the
// saving.
func (a *contactAttempt) kickBlocker(saving time.Duration, restartIsDelayedFallback bool) kickBlock {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	timing := a.s.timing
	if restartIsDelayedFallback {
		saving -= timing.MaxDelayBetweenInitialContactRetries
	}
	switch {
	case a.s.open != a:
		return kickBlockedEnded
	case a.answered:
		return kickBlockedAnswered
	case a.backoffOffset+a.retransmissions < timing.KickMinRetransmissions:
		return kickBlockedRetransmissions
	case saving < timing.KickMinRestartSaving:
		return kickBlockedSaving
	}
	return kickAllowed
}

// waiting reports whether Sigma1 was sent and nobody has answered it: a kick of a
// peer that is awake restarts such an attempt at once.
func (a *contactAttempt) waiting() bool {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	return a.s.open == a && !a.answered
}

// restart ends the attempt for a kick.
func (a *contactAttempt) restart() {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if a.endLocked(0) {
		a.kicked = true
	}
}

// dispose ends an attempt that came to no result of its own — it succeeded,
// or its process ended.
func (a *contactAttempt) dispose() {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	a.endLocked(0)
}

// fail ends the attempt with the error of its handshake. Silence — an
// [exchange.PeerUnresponsiveError] without any message of the peer — leads to
// a fresh Sigma1; anything else is a failure to handle.
func (a *contactAttempt) fail(err error) contactOutcome {
	var ackMissing *exchange.PeerUnresponsiveError
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	switch {
	case a.answered || !errors.As(err, &ackMissing):
		a.endLocked(0)
		return ""
	case a.kicked:
		return contactRestarted
	case !a.endLocked(a.backoffOffset + a.retransmissions + 1):
		return ""
	case a.isRefresh:
		return contactRefreshed
	}
	return contactSwitched
}
