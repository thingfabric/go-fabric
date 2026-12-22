// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// Test access to the groupMembership component's state: the only test
// file that may touch its fields (TestBridgeComponentStateIsPrivate).

// setSettledHook installs the hook that runs after a reconcile run has
// settled and given up its claim.
func (g *groupMembership) setSettledHook(hook func()) {
	g.mu.Lock()
	g.settledHook = hook
	g.mu.Unlock()
}

// retryPending reports whether a retry after a failed join is scheduled.
func (g *groupMembership) retryPending() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.joinRetry != nil
}

// probeLock takes and releases the component lock: a caller blocks while
// the reconciler holds it.
func (g *groupMembership) probeLock() {
	g.mu.Lock()
	_ = g.member // the lock is the probe; the read keeps the section non-empty
	g.mu.Unlock()
}

// lockFree reports whether the component lock is free at this moment.
func (g *groupMembership) lockFree() bool {
	if !g.mu.TryLock() {
		return false
	}
	g.mu.Unlock()
	return true
}
