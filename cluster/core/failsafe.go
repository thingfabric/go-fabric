// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"fmt"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/observe"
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
	// rollbacks are the ends whose rollback still runs
	// (general_commissioning_rollback.go).
	rollbacks failSafeRollbacks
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

// failSafeArm is one request to arm the fail-safe. The three callers differ
// in these fields alone; what they do with a refusal is theirs.
type failSafeArm struct {
	via     failSafeArmVia
	seconds uint32
	// fabric is whom the fail-safe is armed for, 0 for a PASE session
	// before AddNOC.
	fabric datatype.FabricIndex
	// pase: a PASE session asks, also one AddNOC has put on a fabric;
	// paseSession is its id, 0 when not known.
	pase        bool
	paseSession datatype.SessionID
	// breadcrumb is the new Breadcrumb, nil to keep the one there is: only
	// the command carries one (matter.js re-arms a new PASE session's
	// fail-safe with the current value,
	// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:66
	// at 2fc8945be).
	breadcrumb *uint64
}

// failSafeArmVia is who asks for the arm, in the pairing recorder's word
// ([pairsignal.FailSafeArmed]).
type failSafeArmVia string

const (
	// failSafeByCommand is ArmFailSafe: it is held to the reservation of an
	// open window and refused past the cumulative limit.
	failSafeByCommand failSafeArmVia = "command"
	// failSafeByPASE is a PASE session just established.
	failSafeByPASE failSafeArmVia = "pase"
	// failSafeByHost is the role's own arm ([FailSafeControl.ArmFailSafeFor]),
	// for a session that may not exist yet.
	failSafeByHost failSafeArmVia = "internal"
)

// forSession: the arm stands for a session that exists now, so it is
// refused when a rollback ended that session.
func (a failSafeArm) forSession() bool { return a.via != failSafeByHost }

// failSafeRefusal is the answer to an arm the fail-safe does not take:
// BusyWithOtherAdmin for the command.
type failSafeRefusal struct {
	text string
	// holder is the fabric that holds the fail-safe, when that is why.
	holder datatype.FabricIndex
}

// armFailSafe starts the fail-safe for a, or extends the one it already
// holds. A refusal or an error leaves the fail-safe as it was.
//
// What an earlier fail-safe left is settled first
// ([GeneralCommissioning.settled]). An arm for a session that exists is
// refused when a rollback it settled ended that session, on this goroutine or
// another (errGencommArmRolledBack). A closed server arms nothing, whether it
// closed before or meanwhile.
//
// The arm is judged before the role's start, so a refused one rolls nothing
// back, and again after it, since the lock was free. Only an arm that finds
// the fail-safe disarmed starts one: what a commissioner did under its
// fail-safe outlives a re-arm.
func (g *GeneralCommissioning) armFailSafe(ctx context.Context, a failSafeArm) (refused *failSafeRefusal, err error) {
	seen, err := g.watchRollbacks()
	if err != nil {
		return nil, err
	}
	defer g.unwatchRollbacks(seen)
	signal := func() {}
	var starting FailSafeContext
	err = g.settled(ctx, func() error {
		switch {
		case g.failSafe.closed:
			return errGencommClosed
		case seen.endedSessionOf(a):
			return errGencommArmRolledBack
		}
		if refused = g.judgeArmLocked(a); refused != nil {
			return nil
		}
		if g.failSafe.window != nil {
			signal, refused = g.armLocked(ctx, a)
			return nil
		}
		// The start is in flight from this hold on, and only what ends from
		// here counts for it.
		starting = g.failSafeCtx
		g.failSafe.rollbacks.begin()
		*seen = rollbackOutcome{}
		return nil
	})
	if err != nil || refused != nil {
		return refused, err
	}
	if starting != nil {
		signal, refused, err = g.armStarted(ctx, a, seen, g.runFailSafeStart(ctx, starting))
		if err != nil || refused != nil {
			return refused, err
		}
	}
	signal()
	return nil, nil
}

// watchRollbacks collects for an arm what the rollbacks do that end while it
// is under way; errGencommClosed once the server is closed.
func (g *GeneralCommissioning) watchRollbacks() (*rollbackOutcome, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failSafe.closed {
		return nil, errGencommClosed
	}
	return g.failSafe.rollbacks.watch(), nil
}

func (g *GeneralCommissioning) unwatchRollbacks(seen *rollbackOutcome) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failSafe.rollbacks.unwatch(seen)
}

// armStarted arms for a in the hold that ends the role's start, which did
// this. An arm for the session of a fabric that went meanwhile, or whose row
// stayed pending, is errGencommArmFabricUnsettled: the window would be armed
// for a row no command of it wrote.
func (g *GeneralCommissioning) armStarted(ctx context.Context, a failSafeArm, seen *rollbackOutcome, did rollbackOutcome) (signal func(), refused *failSafeRefusal, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failSafe.rollbacks.end(did)
	switch {
	case g.failSafe.closed: // while the lock was free
		return nil, nil, errGencommClosed
	case a.forSession() && a.fabric != 0 && slices.Contains(seen.fabrics, a.fabric):
		return nil, nil, errGencommArmFabricUnsettled
	}
	if refused := g.judgeArmLocked(a); refused != nil {
		return nil, refused, nil
	}
	signal, refused = g.armLocked(ctx, a)
	return signal, refused, nil
}

// armLocked arms a window for a, or moves the deadline of the one there is,
// and answers the recorder's signal of it, to run once mu is free. Caller
// holds mu and has judged a.
func (g *GeneralCommissioning) armLocked(ctx context.Context, a failSafeArm) (signal func(), refused *failSafeRefusal) {
	now := g.clock.Now()
	w := g.failSafe.window
	extends := w != nil
	switch {
	case !extends:
		// The cumulative limit starts with the window, whoever arms it, and
		// no extension moves it: connectedhomeip starts its second timer on
		// an arm from the disarmed state only (src/app/FailSafeContext.cpp:112-116
		// at 043d5633).
		w = &failSafeWindow{
			fabric: a.fabric, armedFabric: a.fabric, overPASE: a.pase, paseSession: a.paseSession,
			cumulativeDeadline: now.Add(g.failSafe.maxCumulative),
		}
		g.failSafe.window = w
	case a.via == failSafeByCommand && now.After(w.cumulativeDeadline):
		return nil, &failSafeRefusal{text: fmt.Sprintf("cumulative fail-safe cap of %d s exceeded", g.failSafe.maxCumulative/time.Second)}
	}
	w.setDeadline(now.Add(time.Duration(a.seconds) * time.Second))
	if a.breadcrumb != nil && g.setBreadcrumbLocked(*a.breadcrumb) {
		g.dataVersion.Bump()
	}
	if !extends && g.sessions != nil {
		// Under this hold, so the attempt is counted before its end can be.
		g.sessions.TrackFailSafeAttempt(ctx, true)
	}
	g.watchFailSafeLocked(ctx)
	return g.failSafeArmSignalLocked(string(a.via), extends, a.seconds), nil
}

// disarmFailSafe is ArmFailSafe with the length 0: it ends the fail-safe a
// may end, with its rollback, and leaves a disarmed one without side
// effect. It waits for nothing, since a rollback itself may ask for it.
func (g *GeneralCommissioning) disarmFailSafe(ctx context.Context, a failSafeArm) *failSafeRefusal {
	g.mu.Lock()
	if refused := g.judgeArmLocked(a); refused != nil || g.failSafe.window == nil {
		g.mu.Unlock()
		return refused
	}
	after := g.endFailSafeLocked(ctx, failSafeEnd{kind: failSafeRolledBack, cause: pairsignal.FailSafeDisarmed, silentBreadcrumb: true})
	g.mu.Unlock()
	after(ctx)
	return nil
}

// judgeArmLocked is whether a may arm, extend or end the fail-safe as it
// stands, nil for yes. Caller holds mu.
//
// While a commissioning window is open the disarmed fail-safe is reserved
// for the PASE commissioner, so the command of a CASE session is refused
// (matter.js
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:82-88
// at 2fc8945be; connectedhomeip
// src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:424-425
// at 043d5633). A PASE session stays one after AddNOC put it on a fabric.
//
// An armed fail-safe belongs to the fabric it is armed for: another one can
// neither extend it nor end it, which would undo a commissioning it has no
// part in (matter.js packages/protocol/src/common/FailsafeTimer.ts:53-57 at
// 2fc8945be).
func (g *GeneralCommissioning) judgeArmLocked(a failSafeArm) *failSafeRefusal {
	w := g.failSafe.window
	switch {
	case w != nil && w.fabric != a.fabric:
		return &failSafeRefusal{text: fmt.Sprintf("fail-safe owned by fabric %d; requesting fabric %d rejected", w.fabric, a.fabric), holder: w.fabric}
	case w == nil && a.via == failSafeByCommand && !a.pase && g.sessions != nil && g.sessions.CommissioningWindowOpen():
		return &failSafeRefusal{text: "the open commissioning window reserves the fail-safe for PASE"}
	}
	return nil
}

// watchFailSafeLocked replaces the watcher by one for the armed window's
// deadline; there is one at a time. It runs with ctx's values and without
// its end: the arm's request, or a host's call with a timeout, does not
// bound the window it armed (#814). Caller holds mu.
func (g *GeneralCommissioning) watchFailSafeLocked(ctx context.Context) {
	g.failSafe.stopWatch()
	w := &failSafeWatch{
		timer: g.clock.NewTimer(clock.Until(g.clock, g.failSafe.window.expiresAt)),
		stop:  make(chan struct{}),
	}
	g.failSafe.watch = w
	go g.watchFailSafeExpiry(context.WithoutCancel(ctx), w)
}

// watchFailSafeExpiry is the goroutine of w: it ends the window when w's
// timer fires over one that is due, and returns when w is stopped.
func (g *GeneralCommissioning) watchFailSafeExpiry(ctx context.Context, w *failSafeWatch) {
	defer w.timer.Stop()
	select {
	case <-w.stop:
		return
	case <-w.timer.C():
	}
	g.mu.Lock()
	if g.failSafe.watch == w {
		g.failSafe.watch = nil
	}
	if g.failSafe.closed || !g.failSafe.due() {
		g.mu.Unlock()
		return
	}
	after := g.endFailSafeLocked(ctx, g.failSafe.window.deadlineEnd())
	g.mu.Unlock()
	// No caller is above this goroutine: a panic of the role, which calls the
	// host's participants, has closed the PASE sessions on its way
	// ([GeneralCommissioning.trackRollbackLocked]) and ends here.
	observe.Contain(g.logger(), "matter.failsafe.panic", "expiry", func() { after(ctx) })
}

// close stops the watcher and waits for every rollback in flight until it
// returns or ctx ends, which is the error; it may be called again after
// one. From its start on no arm is taken and no deadline ends the window.
// It rolls nothing back itself: the node, which stops, ends an armed
// fail-safe after it ([FailSafeControl.ExpireFailSafe]) and closes its
// store last, so no rollback writes into a closed store. What a caller
// leaves uncommitted, the next start rolls back.
func (g *GeneralCommissioning) close(ctx context.Context) error {
	g.mu.Lock()
	g.failSafe.closed = true
	g.failSafe.stopWatch()
	if g.sessions != nil {
		// What ends from here on is the stop's, not an attempt's.
		g.sessions.TrackFailSafeAttempt(ctx, false)
	}
	for {
		done := g.failSafe.rollbacks.done
		g.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("core: GeneralCommissioning: wait for the fail-safe's rollback: %w", ctx.Err())
		}
		g.mu.Lock()
	}
}

// failSafeEnd is one end of the fail-safe.
type failSafeEnd struct {
	kind failSafeEndKind
	// cause is the pairing recorder's word for the end
	// ([pairsignal.FailSafeEnded]).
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
)

// endFailSafeLocked ends the armed window as e says and answers what runs
// once mu is free, in this order: the recorder's signal, the role's rollback with
// the close of the PASE sessions, the telling of the reverted terms and then of
// the Breadcrumb. The two changes are queued here, under ctx, so what is stored
// next is told after them. The rollback counts as in flight from here on
// ([GeneralCommissioning.trackRollbackLocked]). Caller holds mu and runs the
// answer in any case: this call tells nothing until then, and a goroutine that is
// telling already goes on. A Breadcrumb a peer writes while the rollback runs is told
// at its end as well: the write is stored at once, and its answer may precede the
// telling.
//
// The telling is last because a listener is the host's code and may take its
// time: the access of a commissioning that failed ends without waiting for it, and
// a listener that arms a fail-safe finds no rollback in flight that waits for it.
// In matter.js too the Breadcrumb is what a rollback resets last. That reset has its
// own transaction, whose observers run then as well: FailsafeContext.rollback,
// packages/protocol/src/common/FailsafeContext.ts:275-318 at 2fc8945be, and
// ServerNodeFailsafeContext.restoreBreadcrumb,
// packages/node/src/behaviors/general-commissioning/ServerNodeFailsafeContext.ts:84-91
// at 2fc8945be.
//
// Every end resets the Breadcrumb, as both references do on every expiry
// (connectedhomeip
// src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:141-146
// at 043d5633; matter.js packages/protocol/src/common/FailsafeContext.ts:318
// at 2fc8945be). The DataVersion advances when that or the terms moved, as
// matter.js's does; connectedhomeip advances it when the Breadcrumb moved
// (GeneralCommissioningCluster.cpp:377-382, the test
// GeneralCommissioningCluster.cpp:379).
func (g *GeneralCommissioning) endFailSafeLocked(ctx context.Context, e failSafeEnd) (after func(ctx context.Context)) {
	signal, rollback := g.failSafeEndSignalLocked(e.cause), func(context.Context) {}
	if e.kind == failSafeRolledBack {
		rollback = g.trackRollbackLocked(g.failSafe.window)
	}
	g.failSafe.drop()
	// The rollback may store here as well: the removal of the last fabric resets
	// the terms. Its hold tells nothing either.
	resume := g.changes.PauseChanges()
	st := g.changes.Locked(&g.mu)
	terms, breadcrumb := changetx.Snapshot(gencommTCAttrs, g.valueLocked), g.breadcrumb
	breadcrumbReset := g.setBreadcrumbLocked(0)
	if e.kind == failSafeCommitted {
		g.keepTermsLocked()
	} else {
		g.revertTermsLocked()
	}
	moved := changetx.Changed(terms, g.valueLocked)
	if breadcrumbReset || len(moved) > 0 {
		g.dataVersion.Bump()
	}
	st.NotifyValues(ctx, contract.OriginUnknown, moved)
	if breadcrumbReset && !e.silentBreadcrumb {
		st.NotifyValues(ctx, contract.OriginUnknown, []contract.AttributeValue{{ID: gencommAttrBreadcrumb, New: uint64(0), Old: breadcrumb, HasOld: true}})
	}
	return func(ctx context.Context) {
		defer func() { st.Unlock(); resume() }() // told also when the role panics
		// The rollback counts as running since the end was decided, and only its
		// own return takes that back: it runs whatever becomes of the signal.
		defer rollback(ctx)
		signal()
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
	after := g.endFailSafeLocked(ctx, failSafeEnd{kind: failSafeRolledBack, cause: cause})
	g.mu.Unlock()
	after(ctx)
}

// failSafeEndSignalLocked is the record of the armed window's end for
// cause, to run once mu is free. The cause is taken here, at the entry:
// both references' ends share one path that no longer knows it. Caller
// holds mu, before the window goes.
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
