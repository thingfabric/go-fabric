// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
)

// heldTimer is a server's one-shot timer that survives a reassembly: hold
// stops it and keeps its deadline, resume arms it for the time left. The
// server's mutex guards it; expired runs without that mutex and reports the
// expiry back with [heldTimer.claim] once it holds it.
type heldTimer struct {
	clock   clock.Clock
	expired func(ctx context.Context, gen uint64)

	timer clock.Timer // nil: not running
	until time.Time   // the deadline
	// ctx is the arming call's, entered (hostcall.Enter): the expiry runs
	// under it. It goes with the timer, so the server keeps nothing of a
	// finished request.
	ctx context.Context
	gen uint64 // the running timer's; an older one's expiry claims nothing
	// held is set for a timer hold stopped, or arm did not start because
	// the server is held.
	held bool
}

// arm sets the deadline d from now, replacing the one before; with held it
// waits for resume to run.
func (t *heldTimer) arm(ctx context.Context, d time.Duration, held bool) {
	t.stop()
	t.until, t.ctx, t.held = t.clock.Now().Add(d), hostcall.Enter(ctx), held
	if !held {
		t.run(d)
	}
}

//nolint:contextcheck // the context is the arming call's, kept with the timer
func (t *heldTimer) run(d time.Duration) {
	t.gen++
	gen, ctx := t.gen, t.ctx
	t.timer = t.clock.AfterFunc(d, observe.Contained(logger(), "matter.energy.panic", "timer", func() { t.expired(ctx, gen) }))
}

// halt stops a running timer and reports whether there was one.
func (t *heldTimer) halt() bool {
	if t.timer == nil {
		return false
	}
	t.timer.Stop()
	t.timer = nil
	return true
}

// stop ends the timer for good, a held one as well.
func (t *heldTimer) stop() {
	t.halt()
	t.ctx, t.held = nil, false
}

// hold stops the timer until resume.
func (t *heldTimer) hold() {
	if t.halt() {
		t.held = true
	}
}

// resume runs a held timer for the time left to its deadline, at once when
// it passed meanwhile.
func (t *heldTimer) resume() {
	if t.held {
		t.held = false
		t.run(max(t.until.Sub(t.clock.Now()), 0))
	}
}

// left is what a timer that runs or is held has until its deadline, with the context
// it was armed under; false for none.
func (t *heldTimer) left() (d time.Duration, ctx context.Context, ok bool) {
	if t.timer == nil && !t.held {
		return 0, nil, false
	}
	return max(t.until.Sub(t.clock.Now()), 0), t.ctx, true
}

// claim ends the timer for the expiry of gen. It is false for one that was
// stopped, held or armed again after it fired and before it got the
// server's mutex: that expiry does nothing.
func (t *heldTimer) claim(gen uint64) bool {
	if t.timer == nil || gen != t.gen {
		return false
	}
	t.timer, t.ctx = nil, nil
	return true
}

// logger is the package's logger: the process default, as specserver's
// (request_check.go). A server has no configuration of its own to carry
// one.
func logger() *slog.Logger { return slog.Default() }
