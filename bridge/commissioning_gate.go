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
// component of the Bridge (ADR 0005, amendment of 2026-12-11): the budget of
// failed commissioning attempts ([attemptCounter]), the window the fail-safe
// in force was armed in, and the closes of the PASE sessions the bridge
// schedules with the handler turns that hold a deferred close. Its fields are touched
// only in this file and its test-access file
// (TestBridgeComponentStateIsPrivate); the Bridge reaches them through its
// methods. The commissioning window stays a port slot of the Bridge
// (commissioningWindow); attemptWindow is its copy for the attempt count.
//
// mu guards paseClosing and paseDeferred with each entry's timers. It is a leaf lock, taken alone or
// under the Bridge's mu (lock order b.mu → mu, never the reverse): nothing
// of the Bridge, no port and no session registry is called under it; a
// timer handed in is stored, and stopped by the caller after mu is
// released. The counter has a lock of its own, never held together with mu.
// The atomics stand alone.
type commissioningGate struct {
	mu sync.Mutex
	// signals is the node's pairing recorder's sink (internal/pairsignal),
	// set through internal/bridgeseam; nil records nothing.
	signals atomic.Pointer[pairsignal.Sink]
	// counter counts the failed commissioning attempts — PASE pairings that
	// failed, fail-safes that ended without commissioning in the window they
	// were armed in ([Bridge.recordFailedAttempt]).
	counter attemptCounter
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

// countAttempt counts one failed commissioning attempt at now
// ([attemptCounter.fail]).
func (g *commissioningGate) countAttempt(now time.Time) failedAttemptCount {
	return g.counter.fail(g.attemptWin(), now)
}

// lockoutUntil returns the end of the PASE lockout, zero for none
// ([Bridge.paseLockedOut]).
func (g *commissioningGate) lockoutUntil() time.Time { return g.counter.lockedUntil(g.attemptWin()) }

// resetAttempts gives a fresh acceptor its own budget
// ([Bridge.resetPaseFailures]).
func (g *commissioningGate) resetAttempts() { g.counter.reset(g.attemptWin()) }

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
