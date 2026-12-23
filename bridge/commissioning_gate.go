// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// commissioningGate is the state of the commissioning gate, a state
// component of the Bridge (ADR 0005, amendment of 2026-12-11): the budget of
// failed commissioning attempts ([attemptCounter]), the window the fail-safe
// in force was armed in, and the closes of the PASE sessions the bridge
// schedules ([paseCloses]). Its fields are touched
// only in this file and its test-access file
// (TestBridgeComponentStateIsPrivate); the Bridge reaches them through its
// methods. The commissioning window stays a port slot of the Bridge
// (commissioningWindow); attemptWindow is its copy for the attempt count.
//
// The counter and the closes have a lock each, never held together. The
// atomics stand alone.
type commissioningGate struct {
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

	// closes are the PASE sessions the bridge is closing.
	closes paseCloses
}

// closing are the PASE sessions the bridge is closing.
func (g *commissioningGate) closing() *paseCloses { return &g.closes }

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
