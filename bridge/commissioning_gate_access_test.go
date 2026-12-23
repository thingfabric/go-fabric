// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import "time"

// Test access to the commissioningGate component's state: the only test
// file that may touch its fields (TestBridgeComponentStateIsPrivate).

// attempts returns the count of failed commissioning attempts.
func (g *commissioningGate) attempts() int32 {
	g.counter.mu.Lock()
	defer g.counter.mu.Unlock()
	return int32(g.counter.n)
}

// lockOut engages the PASE lockout at now.
func (g *commissioningGate) lockOut(now time.Time) {
	g.counter.mu.Lock()
	defer g.counter.mu.Unlock()
	w := g.attemptWin()
	g.counter.lockLocked(w, stateOf(w), now)
}

// deferredCount returns the number of deferred PASE closes.
func (g *commissioningGate) deferredCount() int { return len(g.closes.waiting()) }

// lockoutStreak returns the lockout's backoff streak.
func (g *commissioningGate) lockoutStreak() int {
	g.counter.mu.Lock()
	defer g.counter.mu.Unlock()
	return g.counter.lockout.streak
}

// lockFree reports whether the lock of the gate's closes is free at this moment.
func (g *commissioningGate) lockFree() bool {
	if !g.closes.mu.TryLock() {
		return false
	}
	g.closes.mu.Unlock()
	return true
}
