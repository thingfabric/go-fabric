// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"time"
)

// attemptCounter is the budget of failed commissioning attempts: the count of
// the window it is for and the timed PASE lockout the last one of a budget
// engages. Count and lockout are one value under one lock, so an attempt is
// counted for one window, and one attempt of a budget engages the lockout.
//
// mu is taken before a window's lock (read); nothing that holds a window's
// lock calls the counter.
type attemptCounter struct {
	mu sync.Mutex
	// n counts the failed attempts of window, the generation of the window
	// open when the last one failed, or closed last. A window opened since
	// starts at 0, as matter.js counts each window's own failedAttempts
	// (packages/protocol/src/protocol/DeviceCommissioner.ts:181-199, :289-299
	// at effbe2151).
	n      int
	window uint64
	// lockout is the one in force; its until is zero for none.
	lockout paseLockout
}

// paseLockout refuses PASE until a time. The refusal ends by itself, so that
// 20 failed attempts do not keep a node that answers PASE without a window
// from ever being paired; each further one without a window opened between
// doubles its time.
type paseLockout struct {
	until  time.Time
	streak int
	// window is the generation of the window whose attempts engaged it, and
	// closes says that this window closes for it: an acceptor attached by the
	// handling of that close is no reason to lift it.
	window uint64
	closes bool
}

// failedAttemptCount is what [attemptCounter.fail] counted.
type failedAttemptCount struct {
	// n is the attempt's number in the window of generation window.
	n      int
	window uint64
	// cooldown is the time of the lockout the attempt engaged, 0 for none.
	cooldown time.Duration
}

// fail counts one failed attempt for w's window — the open one, or the last;
// w is nil without a commissioning window. The one that reaches
// [paseMaxErrors] engages the lockout from now, and the count starts over:
// from then on the lockout refuses PASE, and the next budget is a full one.
func (c *attemptCounter) fail(w *CommissioningWindow, now time.Time) failedAttemptCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := stateOf(w)
	if st.generation != c.window {
		c.n, c.window = 0, st.generation
	}
	c.n++
	counted := failedAttemptCount{n: c.n, window: c.window}
	if c.n >= paseMaxErrors {
		counted.cooldown = c.lockLocked(w, st, now)
	}
	return counted
}

// lockLocked engages the lockout for the attempts in st, w's window, and
// returns its time: [paseLockoutCooldown], doubled with each lockout of the
// streak up to [paseLockoutMaxCooldown]. Caller holds mu.
func (c *attemptCounter) lockLocked(w *CommissioningWindow, st windowState, now time.Time) time.Duration {
	c.liftLocked(w)
	cooldown := paseLockoutCooldown
	for range c.lockout.streak {
		cooldown = min(2*cooldown, paseLockoutMaxCooldown)
	}
	c.lockout = paseLockout{until: now.Add(cooldown), streak: c.lockout.streak + 1, window: st.generation, closes: st.open()}
	c.n = 0
	return cooldown
}

// lockedUntil is the end of the lockout; zero when none is in force or a
// window was opened since.
func (c *attemptCounter) lockedUntil(w *CommissioningWindow) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.liftLocked(w)
	return c.lockout.until
}

// reset starts the count over for a fresh acceptor and ends the lockout,
// unless the lockout closed a window and none was opened since: that acceptor
// comes of the close.
func (c *attemptCounter) reset(w *CommissioningWindow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n = 0
	c.liftLocked(w)
	if !c.lockout.closes {
		c.lockout = paseLockout{}
	}
}

// liftLocked ends the lockout once a window was opened after the one whose
// attempts engaged it. The window the node brings back by itself after the
// close does not count ([CommissioningWindow.lastOpened]). Caller holds mu.
func (c *attemptCounter) liftLocked(w *CommissioningWindow) {
	if w != nil && !c.lockout.until.IsZero() && w.lastOpened() > c.lockout.window {
		c.lockout = paseLockout{}
	}
}

// stateOf is w's state, the zero value without a window.
func stateOf(w *CommissioningWindow) windowState {
	if w == nil {
		return windowState{}
	}
	return w.current()
}
