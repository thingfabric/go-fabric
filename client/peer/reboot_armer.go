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

// awaitedReboot is the wait for one restart of an armed peer: first for the
// peer to return, then for a report of it. One deadline runs in each part.
// The armer's lock guards it; a peer armed again gets a new one, so that what
// the old one's deadline still calls finds itself replaced.
type awaitedReboot struct {
	deadline clock.Timer
	// returned are the sessions of the return: the one that announced it
	// first, then those registered since or established after. None while the
	// peer is away.
	returned []ArmerSession
	// reporters are the sessions a report came over while the peer counted as
	// away: it can report on one before another, which tells us that it is
	// back, is established.
	reporters []ArmerSession
	// reported: the return has shown a report, the subscriptions live.
	reported bool
}

func (w *awaitedReboot) isBack() bool { return len(w.returned) > 0 }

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

	// mu guards armed and what it holds; no context function runs under it.
	mu    sync.Mutex
	armed map[exchange.PeerAddress]*awaitedReboot
}

// NewRebootResubscribeArmer returns an armer over ctx.
func NewRebootResubscribeArmer(ctx RebootArmerContext) *RebootResubscribeArmer {
	log := ctx.Logger
	if log == nil {
		log = slog.Default()
	}
	return &RebootResubscribeArmer{ctx: ctx, clock: clock.Or(ctx.Clock), log: log, armed: map[exchange.PeerAddress]*awaitedReboot{}}
}

// Arm expects peer to restart within the return timeout of applyDelay
// ([RebootReturnTimeout]), replacing a previous arming of it.
func (a *RebootResubscribeArmer) Arm(peer exchange.PeerAddress, applyDelay time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.disarmLocked(peer)
	w := &awaitedReboot{}
	w.deadline = a.clock.AfterFunc(RebootReturnTimeout(applyDelay), func() { a.returnTimedOut(peer, w) })
	a.armed[peer] = w
}

// Disarm forgets peer; a no-op for a peer not armed.
func (a *RebootResubscribeArmer) Disarm(peer exchange.PeerAddress) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.disarmLocked(peer)
}

func (a *RebootResubscribeArmer) disarmLocked(peer exchange.PeerAddress) {
	if w := a.armed[peer]; w != nil {
		w.deadline.Stop()
		delete(a.armed, peer)
	}
}

// Close disarms every peer.
func (a *RebootResubscribeArmer) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for peer := range a.armed {
		a.disarmLocked(peer)
	}
}

// SessionAdded is a newly established session with a peer. The first one an
// armed peer opens announces its return: the sessions registered before it
// close, and the grace window starts. One we opened announces nothing. After
// the return every further one is the return's too; it is no second reboot,
// as a device may open any number of sessions, and the grace window goes on.
func (a *RebootResubscribeArmer) SessionAdded(s ArmerSession) {
	if w := a.join(s); w != nil && a.comeBack(w, s) {
		if fn := a.ctx.ClosePeerSessionsRegisteredBefore; fn != nil {
			fn(s.Peer(), s)
		}
	}
}

// join adds s to the sessions of a peer that is back. When s announces the
// return, the peer is back from here on, for a return deadline too that has
// fired and waits for the lock; join gives the wait to complete with comeBack.
func (a *RebootResubscribeArmer) join(s ArmerSession) *awaitedReboot {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.armed[s.Peer()]
	switch {
	case w == nil:
		return nil
	case w.isBack():
		w.returned = append(w.returned, s)
		return nil
	case s.Initiator():
		return nil
	}
	w.deadline.Stop()
	w.returned = []ArmerSession{s}
	return w
}

// comeBack begins the grace window of w, whose peer announced its return with
// s. The sessions registered since s run a handshake with the returned
// device, or are ours to it; asking for them happens outside the lock, so
// comeBack reports false when the peer was disarmed or armed again meanwhile.
func (a *RebootResubscribeArmer) comeBack(w *awaitedReboot, s ArmerSession) bool {
	since := a.registeredSince(s)
	peer := s.Peer()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.armed[peer] != w {
		return false
	}
	w.returned = append(w.returned, since...)
	w.reported = w.reported || slices.ContainsFunc(w.reporters, func(r ArmerSession) bool { return slices.Contains(w.returned, r) })
	w.deadline = a.clock.AfterFunc(RebootResubscribeGrace, func() { a.graceExpired(peer, w) })
	return true
}

func (a *RebootResubscribeArmer) registeredSince(s ArmerSession) []ArmerSession {
	if a.ctx.SessionsRegisteredSince == nil {
		return nil
	}
	return a.ctx.SessionsRegisteredSince(s)
}

// ReportStarted is a report over a session: one over a session of the
// return keeps the subscriptions; one before the return is remembered, and
// counts once its session turns out to be the return's. Whether a session
// registered after the announcing one is asked when it reports
// (SessionsRegisteredSince); matter.js notes it when it registers
// (packages/protocol/src/peer/RebootResubscribeArmer.ts:127-131 at
// effbe2151).
func (a *RebootResubscribeArmer) ReportStarted(s ArmerSession) {
	if w, announcing := a.noteReport(s); w != nil && slices.Contains(a.registeredSince(announcing), s) {
		a.mu.Lock()
		w.reported = true
		a.mu.Unlock()
	}
}

// noteReport takes note of a report over s. For a session it does not know of
// a peer that is back, it returns the wait and the session that announced the
// return.
func (a *RebootResubscribeArmer) noteReport(s ArmerSession) (w *awaitedReboot, announcing ArmerSession) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w = a.armed[s.Peer()]
	switch {
	case w == nil:
		return nil, nil
	case !w.isBack():
		if !slices.Contains(w.reporters, s) {
			w.reporters = append(w.reporters, s)
		}
		return nil, nil
	case slices.Contains(w.returned, s):
		w.reported = true
		return nil, nil
	}
	return w, w.returned[0]
}

// returnTimedOut recovers a peer that did not return: its sessions are
// given up and its subscriptions closed.
func (a *RebootResubscribeArmer) returnTimedOut(peer exchange.PeerAddress, w *awaitedReboot) {
	a.mu.Lock()
	if a.armed[peer] != w || w.isBack() {
		a.mu.Unlock()
		return
	}
	delete(a.armed, peer)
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

// graceExpired closes the subscriptions of a peer no post-return report
// reached.
func (a *RebootResubscribeArmer) graceExpired(peer exchange.PeerAddress, w *awaitedReboot) {
	a.mu.Lock()
	if a.armed[peer] != w {
		a.mu.Unlock()
		return
	}
	delete(a.armed, peer)
	reported := w.reported
	a.mu.Unlock()
	if fn := a.ctx.CloseSubscriptions; fn != nil && !reported {
		fn(peer)
	}
}
