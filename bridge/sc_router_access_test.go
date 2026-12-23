// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import "time"

// Test access to the scRouter component's state: the only test file that
// may touch its fields (TestBridgeComponentStateIsPrivate). Each takes the
// router's lock.

// recordCount returns the number of Sigma1 records held.
func (r *scRouter) recordCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sigma1Replied)
}

// recordOf returns the Sigma1 record of key.
func (r *scRouter) recordOf(key HandshakeKey) (sigma1Record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	return rec, ok
}

// recordAt returns the Sigma1 record of key, the zero record when none is
// held.
func (r *scRouter) recordAt(key HandshakeKey) sigma1Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sigma1Replied[key]
}

// putRecord seeds the Sigma1 record of key.
func (r *scRouter) putRecord(key HandshakeKey, rec sigma1Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sigma1Replied[key] = rec
}

// dropRecord removes the Sigma1 record of key without stopping its
// deadline, as a record lost by another path would be.
func (r *scRouter) dropRecord(key HandshakeKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sigma1Replied, key)
}

// paseClaimHeld reports whether a handshake holds the single-active-PASE
// claim, whatever its age.
func (r *scRouter) paseClaimHeld() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.paseInFlightSince.IsZero()
}

// agePaseClaim moves the claim's start d into the past (d negative) or
// the future.
func (r *scRouter) agePaseClaim(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paseInFlightSince = r.paseInFlightSince.Add(d)
}

// lockFree reports whether the router's lock is free at this moment.
func (r *scRouter) lockFree() bool {
	if !r.mu.TryLock() {
		return false
	}
	r.mu.Unlock()
	return true
}

// paseClaimNamed reports whether the claim names the handshake key,
// whatever its age.
func (r *scRouter) paseClaimNamed(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.paseInFlightSince.IsZero() && r.paseInFlight == key
}

// setPaseStage sets the message the claimed pairing takes next.
func (r *scRouter) setPaseStage(stage paseStage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paseClaimStage = stage
}

// paseStepsRunning is the number of PASE messages in their handlers.
func (r *scRouter) paseStepsRunning() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.paseSteps)
}

// resumeWaitOf is the wait for the initiator's Success on key, nil for none.
func (r *scRouter) resumeWaitOf(key HandshakeKey) *resumeWait {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resumes[key]
}

// resumeWaits is the number of resumed sessions that wait.
func (r *scRouter) resumeWaits() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.resumes)
}
