// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock"
)

// The reboot armer's timings, matter.js's
// (packages/protocol/src/peer/RebootResubscribeArmer.ts:18-30 at effbe2151).
const (
	// RebootResubscribeGrace is how long a device that came back has to send
	// a report on its own before our subscriptions with it are made anew.
	RebootResubscribeGrace = 30 * time.Second
	// rebootExpectedReturn is how long a device may take to come back once it
	// began to apply.
	rebootExpectedReturn = 3 * time.Minute
	// rebootMaxApplyDelay is what of an apply delay counts: a device need not
	// wait longer.
	rebootMaxApplyDelay = 24 * time.Hour
)

// RebootReturnTimeout is how long an armed device may take to return: the
// apply delay, at least 0 and at most a day, plus three minutes.
func RebootReturnTimeout(applyDelay time.Duration) time.Duration {
	return min(max(applyDelay, 0), rebootMaxApplyDelay) + rebootExpectedReturn
}

// ArmerSession is a secure session as the reboot armer sees it. The armer
// compares sessions with ==, so an implementation is a comparable value
// that is equal for the same session wherever it is handed over — a
// pointer, or a struct of the session's pointer.
type ArmerSession interface {
	// Peer is the session's peer.
	Peer() exchange.PeerAddress
	// Initiator reports a session we opened.
	Initiator() bool
	// CreatedAt is the session's creation time.
	CreatedAt() time.Time
}

// RebootArmerContext is what the reboot armer acts on: the sessions and the
// subscriptions of the controller.
type RebootArmerContext struct {
	// Clock runs the deadlines; nil is the system clock.
	Clock clock.Clock
	// ClosePeerSessionsRegisteredBefore closes the peer's sessions that
	// registered before keep — the dead pre-reboot ones — and keeps keep
	// and every session registered after it, whatever their creation
	// times (exchange.Manager.HandlePeerLossBefore).
	ClosePeerSessionsRegisteredBefore func(peer exchange.PeerAddress, keep ArmerSession)
	// SessionsRegisteredSince returns s and the peer's other open sessions
	// that registered after it, also those whose handshake still runs; none
	// for a session that never registered
	// (exchange.Manager.SessionsRegisteredSince). Nil: only the sessions
	// handed to SessionAdded count as the return's.
	SessionsRegisteredSince func(s ArmerSession) []ArmerSession
	// PeerLost gives every session of the peer up as unresponsive
	// (exchange.Manager.HandlePeerLossBefore without one to keep).
	PeerLost func(peer exchange.PeerAddress)
	// CloseSubscriptions closes our subscriptions with the peer, so the
	// sustained ones re-subscribe (interaction.Subscriptions.CloseForPeer).
	CloseSubscriptions func(peer exchange.PeerAddress)
	// Logger receives the lines; nil is slog.Default.
	Logger *slog.Logger
}

type armState struct {
	returned bool
	// sessions are the return's: the announcing one first, those
	// registered since it when it was handed over, and those established
	// after it.
	sessions []ArmerSession
	// announcing is the session that announced the return; a session
	// registered after it is the return's whenever it reports.
	announcing ArmerSession
	reported   bool
	// reportedBeforeReturn are the sessions a report came over while the
	// return was not known yet: the device can report on one session before
	// another, which tells us that it is back, is established.
	reportedBeforeReturn []ArmerSession
	graceTimer           clock.Timer
	returnTimer          clock.Timer
	gen                  uint64
}

// RebootResubscribeArmer re-subscribes a peer that restarts after an OTA
// apply: armed for a peer, it waits for the peer to return — its first
// session it opens towards us — closes the older sessions, and closes the
// peer's subscriptions unless a report arrives over a post-return session
// within the grace window; a peer that does not return in time is given
// up as unresponsive and its subscriptions closed. The host wires
// SessionAdded and ReportStarted to its session manager and subscription
// registry; the OTA provider path arms a peer when it lets it apply.
// Safe for concurrent use.
//
// Its behaviour is matter.js's
// (packages/protocol/src/peer/RebootResubscribeArmer.ts:66-235 at effbe2151).
type RebootResubscribeArmer struct {
	ctx   RebootArmerContext
	clock clock.Clock
	log   *slog.Logger

	// mu guards armed and gen; no context function runs under it.
	mu    sync.Mutex
	armed map[exchange.PeerAddress]*armState
	gen   uint64
}

// NewRebootResubscribeArmer returns an armer over ctx.
func NewRebootResubscribeArmer(ctx RebootArmerContext) *RebootResubscribeArmer {
	log := ctx.Logger
	if log == nil {
		log = slog.Default()
	}
	return &RebootResubscribeArmer{ctx: ctx, clock: clock.Or(ctx.Clock), log: log, armed: map[exchange.PeerAddress]*armState{}}
}

// Arm expects peer to restart within the return timeout of applyDelay
// ([RebootReturnTimeout]), replacing a previous arming of it.
func (a *RebootResubscribeArmer) Arm(peer exchange.PeerAddress, applyDelay time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev := a.armed[peer]; prev != nil {
		stopTimers(prev)
	}
	a.gen++
	st := &armState{gen: a.gen}
	a.armed[peer] = st
	gen := st.gen
	st.returnTimer = a.clock.AfterFunc(RebootReturnTimeout(applyDelay), func() { a.returnTimedOut(peer, gen) })
}

// Disarm forgets peer; a no-op for a peer not armed.
func (a *RebootResubscribeArmer) Disarm(peer exchange.PeerAddress) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.disarmLocked(peer)
}

func (a *RebootResubscribeArmer) disarmLocked(peer exchange.PeerAddress) {
	if st := a.armed[peer]; st != nil {
		stopTimers(st)
		delete(a.armed, peer)
	}
}

func stopTimers(st *armState) {
	if st.graceTimer != nil {
		st.graceTimer.Stop()
	}
	if st.returnTimer != nil {
		st.returnTimer.Stop()
	}
}

// SessionAdded is a newly established session with a peer: the first one
// an armed peer opens announces its return, so the sessions registered
// before it close and the grace window starts; it and the sessions
// registered since it are the return's, and the return counts as
// reported when one of them carried a report before it; a later one joins
// the return's evidence; one we opened announces nothing.
func (a *RebootResubscribeArmer) SessionAdded(s ArmerSession) {
	peer := s.Peer()
	a.mu.Lock()
	st := a.armed[peer]
	if st == nil {
		a.mu.Unlock()
		return
	}
	if st.returned {
		// Not a second reboot: a device may open any number of sessions. The
		// grace window goes on.
		st.sessions = append(st.sessions, s)
		a.mu.Unlock()
		return
	}
	if s.Initiator() {
		a.mu.Unlock()
		return
	}
	if st.returnTimer != nil {
		st.returnTimer.Stop()
		st.returnTimer = nil
	}
	// The sessions registered since s run a handshake with the returned
	// device, or are ours to it: read outside the lock, as no context
	// function runs under it.
	a.mu.Unlock()
	var since []ArmerSession
	if fn := a.ctx.SessionsRegisteredSince; fn != nil {
		since = fn(s)
	}
	a.mu.Lock()
	if a.armed[peer] != st || st.returned {
		// Re-armed, disarmed or returned meanwhile.
		a.mu.Unlock()
		return
	}
	sessions := []ArmerSession{s}
	for _, x := range since {
		if !slices.Contains(sessions, x) {
			sessions = append(sessions, x)
		}
	}
	reported := slices.ContainsFunc(sessions, func(x ArmerSession) bool { return slices.Contains(st.reportedBeforeReturn, x) })
	st.returned, st.sessions, st.announcing, st.reported, st.reportedBeforeReturn = true, sessions, s, reported, nil
	gen := st.gen
	st.graceTimer = a.clock.AfterFunc(RebootResubscribeGrace, func() { a.graceExpired(peer, gen) })
	a.mu.Unlock()
	if a.ctx.ClosePeerSessionsRegisteredBefore != nil {
		a.ctx.ClosePeerSessionsRegisteredBefore(peer, s)
	}
}

// ReportStarted is a report over a session: one over a session of the
// return keeps the subscriptions; one before the return is remembered, and
// counts once its session turns out to be the return's. Whether a session
// registered after the announcing one is asked when it reports
// (SessionsRegisteredSince); matter.js notes it when it registers
// (packages/protocol/src/peer/RebootResubscribeArmer.ts:127-131 at
// effbe2151).
func (a *RebootResubscribeArmer) ReportStarted(s ArmerSession) {
	peer := s.Peer()
	a.mu.Lock()
	st := a.armed[peer]
	if st == nil {
		a.mu.Unlock()
		return
	}
	if !st.returned {
		if !slices.Contains(st.reportedBeforeReturn, s) {
			st.reportedBeforeReturn = append(st.reportedBeforeReturn, s)
		}
		a.mu.Unlock()
		return
	}
	if slices.Contains(st.sessions, s) {
		st.reported = true
		a.mu.Unlock()
		return
	}
	announcing := st.announcing
	a.mu.Unlock()
	fn := a.ctx.SessionsRegisteredSince
	if fn == nil || !slices.Contains(fn(announcing), s) {
		return
	}
	a.mu.Lock()
	if a.armed[peer] == st {
		st.sessions = append(st.sessions, s)
		st.reported = true
	}
	a.mu.Unlock()
}

// graceExpired closes the subscriptions of a peer no post-return report
// reached.
func (a *RebootResubscribeArmer) graceExpired(peer exchange.PeerAddress, gen uint64) {
	a.mu.Lock()
	st := a.armed[peer]
	if st == nil || st.gen != gen {
		a.mu.Unlock()
		return
	}
	reported := st.reported
	a.disarmLocked(peer)
	a.mu.Unlock()
	if !reported {
		if fn := a.ctx.CloseSubscriptions; fn != nil {
			fn(peer)
		}
	}
}

// returnTimedOut recovers a peer that did not return: its sessions are
// given up and its subscriptions closed.
func (a *RebootResubscribeArmer) returnTimedOut(peer exchange.PeerAddress, gen uint64) {
	a.mu.Lock()
	st := a.armed[peer]
	if st == nil || st.gen != gen || st.returned {
		a.mu.Unlock()
		return
	}
	a.disarmLocked(peer)
	a.mu.Unlock()
	a.log.Info("matter.controller.peer.reboot_return_timeout", slog.String("peer", addressString(peer)),
		slog.String("reason", "the device opened no session after its expected reboot; its sessions and subscriptions are made anew"))
	if fn := a.ctx.PeerLost; fn != nil {
		fn(peer)
	}
	if fn := a.ctx.CloseSubscriptions; fn != nil {
		fn(peer)
	}
}

// Close disarms every peer.
func (a *RebootResubscribeArmer) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for p := range a.armed {
		a.disarmLocked(p)
	}
}
