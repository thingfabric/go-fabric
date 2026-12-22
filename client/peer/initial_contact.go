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
// (packages/protocol/src/peer/InitialContactSchedule.ts:18 at effbe2151).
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

// initialContactSchedule decides how Sigma1 is sent to one address, over all
// the handshakes a connection begins there; each is a [contactAttempt].
//
// It starts with one message that MRP repeats, for as long as
// MaxDelayBetweenInitialContactRetries and at least as often as MRP repeats
// any (the identical phase). If nothing acknowledges it, every further
// attempt sends a new one, on an exchange of its own and
// transmissionsPerRefresh times, and the pauses go on growing from where they
// were (the refreshing phase). A new message gets through where something on
// the way drops repetitions of one it has seen. Whatever else ends an attempt
// — an answer, another error, a kick, the end of the process — begins again
// with the identical phase: the peer was there, or somebody has reason to
// think so.
//
// The phases and their ends are matter.js's
// (packages/protocol/src/peer/InitialContactSchedule.ts:40-177 at effbe2151).
type initialContactSchedule struct {
	timing         Timing
	onUnresponsive func()

	mu                   sync.Mutex
	refreshing           bool
	earlierTransmissions int
	current              *contactAttempt
	unresponsiveSignaled bool
}

func newInitialContactSchedule(timing Timing, onUnresponsive func()) *initialContactSchedule {
	return &initialContactSchedule{timing: timing, onUnresponsive: onUnresponsive}
}

// errAttemptOpen is an attempt begun before the last one was over: a fault of
// this package.
var errAttemptOpen = errors.New("peer: a contact attempt began before the last one was over")

// begin opens the next attempt, with the send options of the phase the
// schedule is in. isDelayedFallback lets it wait the longest pause from its
// first repetition on. An attempt that is still open is an error
// ([errAttemptOpen]).
func (s *initialContactSchedule) begin(isDelayedFallback bool) (*contactAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil {
		return nil, errAttemptOpen
	}
	a := &contactAttempt{s: s, isRefresh: s.refreshing, earlier: s.earlierTransmissions}
	a.maxRetransmissionTime = s.timing.MaxDelayBetweenInitialContactRetries
	if isDelayedFallback {
		a.initialRetransmissionTime = s.timing.MaxDelayBetweenInitialContactRetries
	}
	if a.isRefresh {
		a.maxTransmissions = transmissionsPerRefresh
		a.backoffOffset = a.earlier
	} else {
		a.maxTransmissions = -1 // unlimited
		a.retransmissionTimeLimit = s.timing.MaxDelayBetweenInitialContactRetries
	}
	s.current = a
	return a, nil
}

// resetLocked begins the identical phase, with nothing sent.
func (s *initialContactSchedule) resetLocked() {
	s.refreshing = false
	s.earlierTransmissions = 0
	s.current = nil
	s.unresponsiveSignaled = false
}

// retransmittedLocked reports whether the peer is now to be called
// unresponsive: Sigma1 was repeated more often than MRP repeats a message,
// over all attempts since the last reset. It says so once.
func (s *initialContactSchedule) retransmittedLocked(retransmissions int) bool {
	if !s.unresponsiveSignaled && retransmissions > exchange.MaxTransmissions {
		s.unresponsiveSignaled = true
		return true
	}
	return false
}

// contactAttempt is one handshake of an [initialContactSchedule]. The
// exchange tells it what is sent (onSend) and that the peer has answered
// (onReceive). It is over with the first call of fail, restart or dispose;
// the others then change nothing.
type contactAttempt struct {
	s         *initialContactSchedule
	isRefresh bool
	earlier   int

	// How Sigma1 is sent, as handshake.CASEOptions takes it:
	// MaxInitialRetransmissions (-1 unlimited), MaxInitialRetransmissionTime,
	// InitialRetransmissionTime, InitialRetransmissionTimeLimit,
	// InitialBackoffOffset.
	maxTransmissions          int
	maxRetransmissionTime     time.Duration
	initialRetransmissionTime time.Duration
	retransmissionTimeLimit   time.Duration
	backoffOffset             int

	retransmissions int
	answered        bool
	ended           bool
	restarted       bool
}

// finishLocked ends the attempt and reports whether that was still to do.
func (a *contactAttempt) finishLocked() bool {
	wasCurrent := !a.ended && a.s.current == a
	a.ended = true
	return wasCurrent
}

// onSend takes note of a transmission of Sigma1. What is sent once the peer
// has answered belongs to the handshake and does not count.
func (a *contactAttempt) onSend(retransmission int) {
	a.s.mu.Lock()
	if a.ended || a.answered {
		a.s.mu.Unlock()
		return
	}
	a.retransmissions = retransmission
	signal := a.s.retransmittedLocked(a.earlier + a.retransmissions)
	a.s.mu.Unlock()
	if signal && a.s.onUnresponsive != nil {
		a.s.onUnresponsive()
	}
}

// onReceive takes note that the peer is there.
func (a *contactAttempt) onReceive() {
	a.s.mu.Lock()
	a.answered = true
	a.s.mu.Unlock()
}

// kickBlocker is what keeps a kick from restarting the attempt; it changes
// nothing. saving is how much sooner Sigma1 would go out again after a
// restart at the first pause. With restartIsDelayedFallback the restarted
// attempt would begin at the longest pause, which takes that much off the
// saving.
func (a *contactAttempt) kickBlocker(saving time.Duration, restartIsDelayedFallback bool) kickBlock {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	switch {
	case a.ended:
		return kickBlockedEnded
	case a.answered:
		return kickBlockedAnswered
	case a.earlier+a.retransmissions < a.s.timing.KickMinRetransmissions:
		return kickBlockedRetransmissions
	}
	var restartDelay time.Duration
	if restartIsDelayedFallback {
		restartDelay = a.s.timing.MaxDelayBetweenInitialContactRetries
	}
	if saving-restartDelay < a.s.timing.KickMinRestartSaving {
		return kickBlockedSaving
	}
	return kickAllowed
}

// restart ends the attempt for a kick; the next one begins with the identical
// phase.
func (a *contactAttempt) restart() {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if a.finishLocked() {
		a.restarted = true
		a.s.resetLocked()
	}
}

// fail ends the attempt with the error of its handshake. Only an
// unacknowledged Sigma1 — an [exchange.PeerUnresponsiveError] without any
// message of the peer — keeps the count of transmissions and leads to a fresh
// one; with anything else the count is forgotten and the failure is one to
// handle.
func (a *contactAttempt) fail(err error) contactOutcome {
	var ackMissing *exchange.PeerUnresponsiveError
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	unacknowledged := !a.answered && errors.As(err, &ackMissing)
	if a.restarted {
		if unacknowledged {
			return contactRestarted
		}
		return ""
	}
	if !a.finishLocked() {
		return ""
	}
	if !unacknowledged {
		a.s.resetLocked()
		return ""
	}
	a.s.earlierTransmissions = a.earlier + a.retransmissions + 1
	a.s.current = nil
	a.s.refreshing = true
	if a.isRefresh {
		return contactRefreshed
	}
	return contactSwitched
}

// dispose ends an attempt that came to no result of its own — it succeeded,
// or its process ended.
func (a *contactAttempt) dispose() {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if a.finishLocked() {
		a.s.resetLocked()
	}
}
