// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/internal/pairsignal"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// commissioningGate is the state of the commissioning gate, a state
// component of the Bridge (ADR 0005, amendment of 2026-12-11): the count of
// failed commissioning attempts with the window it belongs to, the timed
// PASE lockout, and the closes of the PASE sessions the bridge schedules
// with the handler turns that hold a deferred close. Its fields are touched
// only in this file and its test-access file
// (TestBridgeComponentStateIsPrivate); the Bridge reaches them through its
// methods. The commissioning window stays a port slot of the Bridge
// (commissioningWindow); attemptWindow is its copy for the attempt count.
//
// mu guards paseLockoutUntil, paseLockoutStreak, paseClosing and
// paseDeferred with each entry's timers. It is a leaf lock, taken alone or
// under the Bridge's mu (lock order b.mu → mu, never the reverse): nothing
// of the Bridge, no port and no session registry is called under it; a
// timer handed in is stored, and stopped by the caller after mu is
// released. failedAttemptsMu guards failedAttemptsWindow, in the lock order
// failedAttemptsMu → the window's mu (read); nothing holding the window's
// mu takes it, and mu and failedAttemptsMu are never held together. The
// atomics stand alone.
type commissioningGate struct {
	mu sync.Mutex
	// signals is the node's pairing recorder's sink (internal/pairsignal),
	// set through internal/bridgeseam; nil records nothing.
	signals atomic.Pointer[pairsignal.Sink]
	// failedAttempts counts the failed commissioning attempts — PASE
	// pairings that failed, fail-safes that ended without commissioning in
	// the window they were armed in — so the bridge closes the window at
	// [paseMaxErrors], as matter.js counts a window's failedAttempts
	// (packages/protocol/src/protocol/DeviceCommissioner.ts:181-199 at
	// effbe2151). Reset when a window opens (failedAttemptsWindow), when a
	// new PASE acceptor is installed and when the cap fires. See
	// [Bridge.recordFailedAttempt].
	failedAttempts atomic.Int32
	// failedAttemptsMu guards failedAttemptsWindow: the generation of the
	// window the count belongs to ([CommissioningWindow.windowGeneration]).
	failedAttemptsMu     sync.Mutex
	failedAttemptsWindow uint64
	// attemptWindow is commissioningWindow for the attempt count, read
	// without b.mu: the fail-safe's start is recorded, and the window asked
	// for, under the GeneralCommissioning server's lock
	// (contract.CommissioningSessions).
	attemptWindow atomic.Pointer[CommissioningWindow]
	// failSafeWindow is the generation of the window open when the fail-safe
	// in force started, 0 when none was open (or the server closed); its end
	// counts as a failed attempt iff that window is still open
	// ([Bridge.failSafeSessionsClosed]).
	failSafeWindow atomic.Uint64
	// failSafeTracked: the root's GeneralCommissioning reports its
	// fail-safe contexts, so failSafeWindow 0 says none was open.
	failSafeTracked atomic.Bool

	// paseLockoutUntil / paseLockoutStreak implement the timed half of
	// the brute-force cap: reaching [paseMaxErrors] refuses PASE until
	// paseLockoutUntil, and each further lockout without an operator
	// intervention doubles the cooldown up to [paseLockoutMaxCooldown].
	// The cooldown is what makes the refusal recoverable — an
	// uncommissioned bridge keeps its configured-passcode acceptor armed
	// with no window open, so a permanent latch would let any LAN host
	// disable pairing for the daemon's lifetime. Guarded by mu; a zero
	// paseLockoutUntil means "never locked out". See
	// [Bridge.recordFailedAttempt] and [Bridge.paseLockedOut].
	paseLockoutUntil  time.Time
	paseLockoutStreak int

	// paseLockoutWindow is the generation of the window whose attempts
	// engaged the lockout (0: before the first), and paseLockoutCloses
	// says that the cap closes that window. The lockout ends when a window
	// is opened after it ([commissioningGate.liftLocked]). Until then an
	// acceptor attached by the handling of that close — the opener's
	// restore, the node's own window coming back — keeps it: cleared
	// there, the guessing would go on at full rate. Guarded by mu.
	paseLockoutWindow uint64
	paseLockoutCloses bool

	// paseClosing names the PASE sessions whose close the bridge has
	// scheduled and not yet run ([Bridge.paseSessionsCloser]): they are
	// closing, and do not keep a new PASE exchange out
	// ([Bridge.paseSessionExists]). Guarded by mu.
	paseClosing map[datatype.SessionID]struct{}
	// paseDeferred holds the graceful close of each revoked PASE session
	// that waits for the session to become idle
	// ([Bridge.closePASESessionsOnRevoke]); paseDeferredN counts it for the
	// receive path's fast check. Guarded by mu.
	paseDeferred  map[datatype.SessionID]*paseDeferredClose
	paseDeferredN atomic.Int32
	// sessionTurns counts the handler turns running per secure session
	// ([Bridge.enterSessionTurn]): session id → *atomic.Int32, the entry
	// dropped when the session closes ([Bridge.SessionClosed]).
	sessionTurns sessionMap
}

// setAttemptWindow records w, the attached window, for the attempt count
// ([Bridge.AttachCommissioningWindow]).
func (g *commissioningGate) setAttemptWindow(w *CommissioningWindow) { g.attemptWindow.Store(w) }

// attemptWin returns the attached window, nil when none is attached; read
// without the Bridge's lock.
func (g *commissioningGate) attemptWin() *CommissioningWindow { return g.attemptWindow.Load() }

// countAttempt counts one failed commissioning attempt for the window open
// now — the count starts again at the first attempt after a window opened
// — and returns the count with that window's generation
// ([Bridge.recordFailedAttempt]).
func (g *commissioningGate) countAttempt() (n int32, window uint64) {
	g.failedAttemptsMu.Lock()
	defer g.failedAttemptsMu.Unlock()
	// The generation is read under failedAttemptsMu, so attempts racing a
	// window open are ordered with the read: the count starts again once,
	// not once per interleaving. Lock order failedAttemptsMu → w.mu (read);
	// nothing holding w.mu takes failedAttemptsMu.
	var generation uint64
	if w := g.attemptWindow.Load(); w != nil {
		generation, _ = w.windowGeneration()
	}
	if generation != g.failedAttemptsWindow {
		// A window opened since the last attempt: its count starts at 0.
		g.failedAttemptsWindow = generation
		g.failedAttempts.Store(0)
	}
	return g.failedAttempts.Add(1), generation
}

// engageLockout refuses PASE for a cooldown from now that doubles with each
// lockout of the streak, up to [paseLockoutMaxCooldown], starts the count
// over and returns the cooldown ([Bridge.engagePaseLockout]). window is the
// generation the attempts were counted for.
func (g *commissioningGate) engageLockout(now time.Time, window uint64) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.liftLocked()
	g.paseLockoutStreak++
	cooldown := paseLockoutCooldown
	for range g.paseLockoutStreak - 1 {
		if cooldown >= paseLockoutMaxCooldown {
			break
		}
		cooldown *= 2
	}
	cooldown = min(cooldown, paseLockoutMaxCooldown)
	g.paseLockoutUntil = now.Add(cooldown)
	g.paseLockoutWindow, g.paseLockoutCloses = window, false
	if w := g.attemptWindow.Load(); w != nil {
		current, open := w.windowGeneration()
		g.paseLockoutCloses = open && current == window
	}
	g.failedAttempts.Store(0)
	return cooldown
}

// lockoutUntil returns the end of the lockout, zero when none is in force
// or a window was opened since ([Bridge.paseLockedOut]).
func (g *commissioningGate) lockoutUntil() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.liftLocked()
	return g.paseLockoutUntil
}

// clearCount starts the count of failed attempts over.
func (g *commissioningGate) clearCount() { g.failedAttempts.Store(0) }

// clearLockout clears the lockout and its streak for a fresh acceptor
// ([Bridge.resetPaseFailures]), unless the cap closed a window for it and
// none was opened since: that acceptor comes of the close.
func (g *commissioningGate) clearLockout() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.liftLocked()
	if !g.paseLockoutCloses {
		g.endLockoutLocked()
	}
}

// liftLocked ends the lockout once a window was opened after the one whose
// attempts engaged it. The window the node brings back by itself after the
// cap's close does not count ([CommissioningWindow.lastOpened]). Caller
// holds mu; the window's lock is taken under it.
func (g *commissioningGate) liftLocked() {
	if g.paseLockoutUntil.IsZero() {
		return
	}
	if w := g.attemptWindow.Load(); w != nil && w.lastOpened() > g.paseLockoutWindow {
		g.endLockoutLocked()
	}
}

// endLockoutLocked ends the lockout and its streak. Caller holds mu.
func (g *commissioningGate) endLockoutLocked() {
	g.paseLockoutUntil = time.Time{}
	g.paseLockoutStreak = 0
	g.paseLockoutWindow, g.paseLockoutCloses = 0, false
}

// trackFailSafe records the generation of the window open when a fail-safe
// starts (none: 0), and forgets it when the server closes
// ([Bridge.trackFailSafeAttempt]).
func (g *commissioningGate) trackFailSafe(started bool) {
	var armedIn uint64
	if started {
		g.failSafeTracked.Store(true)
		if w := g.attemptWindow.Load(); w != nil {
			if generation, open := w.windowGeneration(); open {
				armedIn = generation
			}
		}
	}
	g.failSafeWindow.Store(armedIn)
}

// endsWithCommissioning reports whether a CommissioningComplete ends the
// window open now. While a fail-safe is armed no administrator opens a window, so
// an administrator's window other than the one the completed fail-safe was
// armed in opened after that fail-safe ended: it is not this
// commissioning's and stays ([commissioningSessions.EndCommissioning]).
func (g *commissioningGate) endsWithCommissioning(own bool, generation uint64) bool {
	return own || !g.failSafeTracked.Load() || generation == g.failSafeWindow.Load()
}

// failSafeEndCounts takes the record of the fail-safe in force and reports
// whether its end is a failed attempt: the window it was armed in is still
// open ([Bridge.failSafeSessionsClosed]).
func (g *commissioningGate) failSafeEndCounts() bool {
	if armedIn := g.failSafeWindow.Swap(0); armedIn != 0 {
		if w := g.attemptWindow.Load(); w != nil {
			if generation, open := w.windowGeneration(); open && generation == armedIn {
				return true
			}
		}
	}
	return false
}

// markClosing names ids closing ([Bridge.paseSessionsCloser]).
func (g *commissioningGate) markClosing(ids []datatype.SessionID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paseClosing == nil {
		g.paseClosing = make(map[datatype.SessionID]struct{})
	}
	for _, id := range ids {
		g.paseClosing[id] = struct{}{}
	}
}

// unmarkClosing forgets that ids are closing.
func (g *commissioningGate) unmarkClosing(ids ...datatype.SessionID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range ids {
		delete(g.paseClosing, id)
	}
}

// anyNotClosing reports whether one of ids is not closing
// ([Bridge.paseSessionExists]).
func (g *commissioningGate) anyNotClosing(ids []datatype.SessionID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range ids {
		if _, closing := g.paseClosing[id]; !closing {
			return true
		}
	}
	return false
}

// markDeferred marks each of ids closing with a deferred close and returns
// those it marked ([Bridge.markPASECloses]).
func (g *commissioningGate) markDeferred(ids []datatype.SessionID) []datatype.SessionID {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paseClosing == nil {
		g.paseClosing = make(map[datatype.SessionID]struct{})
	}
	if g.paseDeferred == nil {
		g.paseDeferred = make(map[datatype.SessionID]*paseDeferredClose)
	}
	marked := ids[:0:0]
	for _, id := range ids {
		// paseClosing holds every deferred id and every id a force close
		// waits to close (the fail-safe's rollback, CommissioningComplete):
		// a closing session is not closed again (Session.ts:305-307 at effbe2151).
		if _, closing := g.paseClosing[id]; closing {
			continue
		}
		g.paseClosing[id] = struct{}{}
		g.paseDeferred[id] = &paseDeferredClose{}
		g.paseDeferredN.Add(1)
		marked = append(marked, id)
	}
	return marked
}

// deferredIDs returns the sessions with a deferred close.
func (g *commissioningGate) deferredIDs() []datatype.SessionID {
	g.mu.Lock()
	defer g.mu.Unlock()
	ids := make([]datatype.SessionID, 0, len(g.paseDeferred))
	for id := range g.paseDeferred {
		ids = append(ids, id)
	}
	return ids
}

// noneDeferred is the receive path's fast check: no close is deferred.
func (g *commissioningGate) noneDeferred() bool { return g.paseDeferredN.Load() == 0 }

// deferred reports whether sessionID's close is deferred.
func (g *commissioningGate) deferred(sessionID datatype.SessionID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.paseDeferred[sessionID]
	return ok
}

// setDeferralCap gives sessionID's deferred close its cap timer t unless
// it has one or is gone, and reports whether it took t
// ([Bridge.closePASESessionsOnRevoke]).
func (g *commissioningGate) setDeferralCap(sessionID datatype.SessionID, t clock.Timer) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if st := g.paseDeferred[sessionID]; st != nil && st.cap == nil {
		st.cap = t
		return true
	}
	return false
}

// swapTimedRecheck gives sessionID's deferred close its timed re-check t
// and returns the one it replaces; found is false when the close is gone
// ([Bridge.recheckPASEClose]).
func (g *commissioningGate) swapTimedRecheck(sessionID datatype.SessionID, t clock.Timer) (prev clock.Timer, found bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.paseDeferred[sessionID]
	if st == nil {
		return nil, false
	}
	prev, st.timed = st.timed, t
	return prev, true
}

// takeDeferred removes sessionID's deferred close and returns it, nil when
// there is none ([Bridge.takePASEClose]).
func (g *commissioningGate) takeDeferred(sessionID datatype.SessionID) *paseDeferredClose {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.paseDeferred[sessionID]
	if st != nil {
		delete(g.paseDeferred, sessionID)
		g.paseDeferredN.Add(-1)
	}
	return st
}

// turnCounter returns sessionID's turn counter, made on first use
// ([Bridge.enterSessionTurn]).
func (g *commissioningGate) turnCounter(sessionID datatype.SessionID) *atomic.Int32 {
	v, ok := g.sessionTurns.Load(sessionID)
	if !ok {
		v, _ = g.sessionTurns.LoadOrStore(sessionID, new(atomic.Int32))
	}
	turn, _ := v.(*atomic.Int32)
	return turn
}

// turnsOf is the number of handler turns running on sessionID.
func (g *commissioningGate) turnsOf(sessionID datatype.SessionID) int32 {
	v, ok := g.sessionTurns.Load(sessionID)
	if !ok {
		return 0
	}
	turn, _ := v.(*atomic.Int32)
	return turn.Load()
}

// forgetTurns drops sessionID's turn counter.
func (g *commissioningGate) forgetTurns(sessionID datatype.SessionID) {
	g.sessionTurns.Delete(sessionID)
}

// pairingSink is the node's pairing recorder's sink, nil for none
// ([Bridge.pairSignal]).
func (g *commissioningGate) pairingSink() *pairsignal.Sink { return g.signals.Load() }

// setPairingSink installs sink; nil removes it.
func (g *commissioningGate) setPairingSink(sink pairsignal.Sink) {
	if sink == nil {
		g.signals.Store(nil)
		return
	}
	g.signals.Store(&sink)
}
