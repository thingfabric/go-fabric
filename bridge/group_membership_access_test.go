// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// Test access to the groupMembership component's state: the only test
// file that may touch its fields (TestBridgeComponentStateIsPrivate).

// started is the socket in use, nil without one.
func (g *groupMembership) started() *groupSocket {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.socket
}

// retryPending reports whether a retry after a failed join is scheduled.
func (g *groupMembership) retryPending() bool {
	s := g.started()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retry != nil
}

// probeLock takes and releases the component's locks, s's among them: a caller
// blocks while the reconciler holds one.
func (g *groupMembership) probeLock(s *groupSocket) {
	_ = g.started()
	s.mu.Lock()
	_ = s.stopped // the lock is the probe; the read keeps the section non-empty
	s.mu.Unlock()
}

// lockFree reports whether the component's locks are free at this moment.
func (g *groupMembership) lockFree() bool {
	if !g.mu.TryLock() {
		return false
	}
	s := g.socket
	g.mu.Unlock()
	if s == nil {
		return true
	}
	if !s.mu.TryLock() {
		return false
	}
	s.mu.Unlock()
	return true
}
