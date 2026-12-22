// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// Test access to the commissioningGate component's state: the only test
// file that may touch its fields (TestBridgeComponentStateIsPrivate).

// attempts returns the count of failed commissioning attempts.
func (g *commissioningGate) attempts() int32 { return g.failedAttempts.Load() }

// deferredCount returns the number of deferred PASE closes.
func (g *commissioningGate) deferredCount() int32 { return g.paseDeferredN.Load() }

// lockoutStreak returns the lockout's backoff streak.
func (g *commissioningGate) lockoutStreak() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.paseLockoutStreak
}

// lockFree reports whether the gate's lock is free at this moment.
func (g *commissioningGate) lockFree() bool {
	if !g.mu.TryLock() {
		return false
	}
	g.mu.Unlock()
	return true
}
