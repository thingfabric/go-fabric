// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

// Test access to the commissioningGate component's state: the only test
// file that may touch its fields (TestBridgeComponentStateIsPrivate).

// attempts returns the count of failed commissioning attempts.
func (g *commissioningGate) attempts() int32 { return g.failedAttempts.Load() }

// deferredCount returns the number of deferred PASE closes.
func (g *commissioningGate) deferredCount() int32 { return g.paseDeferredN.Load() }

// lockoutStreak returns the lockout's backoff streak. The caller holds the
// Bridge's mu.
func (g *commissioningGate) lockoutStreak() int { return g.paseLockoutStreak }
