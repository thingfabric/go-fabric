// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// failSafe is the state of a [GeneralCommissioning] server's fail-safe:
// disarmed without a window, armed with one, and closed for good on top of
// either once the node stops. It has no lock of its own: the server's mu
// guards it, and everything here that ends in Locked is called under it.
//
// What a window is, is one value: it is set whole by the arm that starts
// the fail-safe and dropped whole by whatever ends it, so nothing of one
// commissioning attempt reaches the next.
type failSafe struct {
	clock clock.Clock
	// maxCumulative is how long a window lasts at most, however often it is
	// extended ([GeneralCommissioningConfig].MaxCumulativeFailsafeSeconds).
	maxCumulative time.Duration
	// window is the armed window, nil while disarmed. One whose deadline
	// passed is still here until its watcher, or the next command, ends it:
	// a reader asks open, not whether there is a window.
	window *failSafeWindow
	// watch is the timer of the armed window, nil when none runs.
	watch *failSafeWatch
	// closed: the node stops. No arm is taken and no deadline ends a window
	// from here on.
	closed bool
}

// failSafeWindow is one armed fail-safe, from the arm that started it to
// its end; an extension moves its deadline only.
type failSafeWindow struct {
	// fabric is whom the window is armed for: 0 for a PASE session, until
	// AddNOC re-stamps it with the fabric it installed.
	fabric datatype.FabricIndex
	// fabricAdded: fabric is one an AddNOC installed under this window, so
	// the rollback removes it.
	fabricAdded bool
	// armedFabric is the fabric of the session that started the window, 0
	// for a PASE session; a re-stamp leaves it.
	armedFabric datatype.FabricIndex
	// overPASE: a PASE session started the window, not an administrator.
	overPASE bool
	// paseSession is that PASE session, 0 when the arm named none.
	paseSession datatype.SessionID
	// expiresAt is the deadline, never later than cumulativeDeadline, which
	// the start sets and no extension moves.
	expiresAt, cumulativeDeadline time.Time
}

// expiry is what the window's end reports to the role.
func (w *failSafeWindow) expiry() FailSafeExpiry {
	return FailSafeExpiry{ArmedFabric: w.armedFabric, AddedFabric: w.addedFabric(), OverPASE: w.overPASE}
}

// addedFabric is the fabric the window's rollback removes, 0 for none.
func (w *failSafeWindow) addedFabric() datatype.FabricIndex {
	if w.fabricAdded {
		return w.fabric
	}
	return 0
}

// setDeadline moves the window's end to at, or to the cumulative limit when
// that comes first.
func (w *failSafeWindow) setDeadline(at time.Time) {
	if at.After(w.cumulativeDeadline) {
		at = w.cumulativeDeadline
	}
	w.expiresAt = at
}

// open reports a window that is armed and not due: what every reader of the
// fail-safe calls armed.
func (f *failSafe) open() bool {
	return f.window != nil && f.window.expiresAt.After(f.clock.Now())
}

// due reports a window whose deadline has passed and that nothing ended
// yet.
func (f *failSafe) due() bool { return f.window != nil && !f.open() }

// drop ends the window's state and its timer.
func (f *failSafe) drop() {
	f.window = nil
	f.stopWatch()
}

// failSafeWatch is the expiry watcher of one window: its timer and the
// channel that ends it early.
type failSafeWatch struct {
	timer clock.Timer
	stop  chan struct{}
}

// stopWatch ends the watcher, if one runs.
func (f *failSafe) stopWatch() {
	w := f.watch
	if w == nil {
		return
	}
	f.watch = nil
	w.timer.Stop()
	close(w.stop)
}

// failSafeEnd is one end of the fail-safe.
type failSafeEnd struct {
	kind failSafeEndKind
	// cause is the pairing recorder's word for the end
	// ([pairsignal.FailSafeEnded]); "" records none.
	cause string
	// silentBreadcrumb: the Breadcrumb's reset is not reported here. Set by
	// the commands of this cluster, whose changes the bridge finds by
	// comparing the cluster before and after the invoke.
	silentBreadcrumb bool
}

// failSafeEndKind is what the end does with what the commissioning did.
type failSafeEndKind uint8

const (
	// failSafeRolledBack undoes it: the terms here, the rest through the
	// role ([FailSafeContext].FailSafeExpired), and the PASE sessions close.
	failSafeRolledBack failSafeEndKind = iota
	// failSafeCommitted keeps it: the caller has stored it.
	failSafeCommitted
	// failSafeReset drops the state alone, for a caller that runs inside
	// the role's rollback: the terms are undone, the role is not called.
	failSafeReset
)

// endFailSafeLocked ends the armed window as e says and answers what runs
// once mu is free, in this order: the recorder's signal, the report of the
// reverted terms, the report of the Breadcrumb, the role's rollback with
// the close of the PASE sessions. That rollback counts as in flight from
// here on ([GeneralCommissioning.trackRollbackLocked]). Caller holds mu.
//
// Every end resets the Breadcrumb and advances the DataVersion, as both
// references do on every expiry (connectedhomeip
// src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:141-146
// at 043d5633; matter.js packages/protocol/src/common/FailsafeContext.ts:318
// at effbe2151).
func (g *GeneralCommissioning) endFailSafeLocked(e failSafeEnd) (after func(ctx context.Context)) {
	signal, rollback := func() {}, func(context.Context) {}
	if e.cause != "" {
		signal = g.failSafeEndSignalLocked(e.cause)
	}
	if e.kind == failSafeRolledBack {
		rollback = g.trackRollbackLocked(g.failSafe.window)
	}
	reportBreadcrumb := g.breadcrumb != 0 && !e.silentBreadcrumb
	g.failSafe.drop()
	g.breadcrumb = 0
	termsReverted := false
	if e.kind == failSafeCommitted {
		g.keepTermsLocked()
	} else {
		termsReverted = g.revertTermsLocked()
	}
	g.dataVersion.Bump()
	return func(ctx context.Context) {
		signal()
		if termsReverted {
			g.changes.Notify(ctx, gencommTCAttrs...)
		}
		if reportBreadcrumb {
			g.changes.Notify(ctx, gencommAttrBreadcrumb)
		}
		rollback(ctx)
	}
}

// deadlineEnd is the end the window's own deadline brings, by which of its
// two limits it reached.
func (w *failSafeWindow) deadlineEnd() failSafeEnd {
	cause := pairsignal.FailSafeTimer
	if !w.expiresAt.Before(w.cumulativeDeadline) {
		cause = pairsignal.FailSafeCumulative
	}
	return failSafeEnd{kind: failSafeRolledBack, cause: cause}
}

// expireFailSafeIf ends the fail-safe before its time, with the rollback
// its deadline runs, when it is armed and which accepts its window; it does
// nothing otherwise. The window is gone before the rollback runs, so one
// that asks for another end finds none.
func (g *GeneralCommissioning) expireFailSafeIf(ctx context.Context, cause string, which func(w *failSafeWindow) bool) {
	g.mu.Lock()
	w := g.failSafe.window
	if w == nil || !which(w) {
		g.mu.Unlock()
		return
	}
	after := g.endFailSafeLocked(failSafeEnd{kind: failSafeRolledBack, cause: cause, silentBreadcrumb: true})
	g.mu.Unlock()
	after(ctx)
}

// failSafeEndSignalLocked is the record of the armed window's end for
// cause, to run once mu is free. The cause is taken here, at the entry:
// both references' ends share one path that no longer knows it
// (notes/reads/2026-12-14-fact-pairing-report-node.md §1.4). Caller holds
// mu, before the window goes.
func (g *GeneralCommissioning) failSafeEndSignalLocked(cause string) func() {
	p := g.pairSink.Load()
	if p == nil {
		return func() {}
	}
	w := g.failSafe.window
	e := pairsignal.Event{
		At: g.clock.Now(), Kind: pairsignal.FailSafeEnded, Cause: cause,
		FabricIndex: uint8(w.fabric), FabricAdded: w.fabricAdded, Expires: w.expiresAt, Cumulative: w.cumulativeDeadline,
	}
	return func() { (*p)(e) }
}

// failSafeArmSignalLocked is the record of an arm — via "pase", "command"
// or "internal", extended when it extended a window — to run once mu is
// free. Caller holds mu, after the arm.
func (g *GeneralCommissioning) failSafeArmSignalLocked(via string, extended bool, seconds uint32) func() {
	p := g.pairSink.Load()
	if p == nil {
		return func() {}
	}
	w := g.failSafe.window
	e := pairsignal.Event{
		At: g.clock.Now(), Kind: pairsignal.FailSafeArmed, Cause: via, Extended: extended, Seconds: seconds,
		FabricIndex: uint8(w.fabric), Expires: w.expiresAt, Cumulative: w.cumulativeDeadline,
	}
	return func() { (*p)(e) }
}
