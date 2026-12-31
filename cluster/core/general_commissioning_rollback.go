// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// The order between the end of one fail-safe and the start of the next.
//
// A fail-safe ends under the server's lock, and what the commissioning did
// is undone after it: the role's rollback reaches the store and other
// servers. An arm in between would find a disarmed fail-safe and start a
// new one over rows the rollback has not read yet. So a rollback is in
// flight from the hold that ended its window until it returns
// ([failSafeRollbacks]), and an arm settles first
// ([GeneralCommissioning.settled]): it ends a window that is due but whose
// watcher has not run and waits for every rollback in flight. Each rollback
// tells the arms that wait what it did ([rollbackOutcome]), so an arm learns
// whether one of them ended the session it arms for.

// rollbackOutcome is what a rollback did that an arm waiting for it must know.
type rollbackOutcome struct {
	// closedPASE: the session owner closed the PASE sessions; sessions are
	// those it named.
	closedPASE bool
	sessions   []datatype.SessionID
	// fabrics are the fabrics it removed, or whose row it had to leave
	// pending.
	fabrics []datatype.FabricIndex
}

// add takes in what another rollback did.
func (o *rollbackOutcome) add(more rollbackOutcome) {
	o.closedPASE = o.closedPASE || more.closedPASE
	o.sessions = append(o.sessions, more.sessions...)
	o.fabrics = append(o.fabrics, more.fabrics...)
}

// endedSessionOf reports whether the session the arm a stands for is gone: the
// window would be armed for nobody, and until its deadline every other
// administrator's ArmFailSafe and every window would be Busy.
//
// An arm over PASE names its session, the command's as the arm of a new session
// does, so only a close that named the same session counts: the sessions close
// early in the rollback, and one opened during the rest of it stays. The session
// a command runs on is among the named ones although its own close waits for the
// response. Any close of the PASE sessions ends an arm that names none.
func (o *rollbackOutcome) endedSessionOf(a failSafeArm) bool {
	switch {
	case !a.forSession():
		return false
	case a.pase && a.paseSession != 0:
		return slices.Contains(o.sessions, a.paseSession)
	case a.fabric == 0:
		return o.closedPASE
	}
	return slices.Contains(o.fabrics, a.fabric)
}

// failSafeRollbacks are the rollbacks in flight and the arms that wait for
// them. The server's mu guards it.
type failSafeRollbacks struct {
	// running rollbacks; done is closed when the last returns, nil while
	// none runs.
	running int
	done    chan struct{}
	// ended counts those of a fail-safe that ended, which the start of a new
	// one ([GeneralCommissioning.runFailSafeStart]) is not
	// ([GeneralCommissioning.FailSafeArmed]).
	ended int
	// waiting are the arms under way, each with what the rollbacks did that
	// ended since it came.
	waiting map[*rollbackOutcome]struct{}
}

// begin takes a rollback into flight.
func (r *failSafeRollbacks) begin() {
	if r.done == nil {
		r.done = make(chan struct{})
	}
	r.running++
}

// end takes one out of flight, tells the arms what it did and wakes them when
// it was the last.
func (r *failSafeRollbacks) end(did rollbackOutcome) {
	for seen := range r.waiting {
		seen.add(did)
	}
	r.running--
	if r.running == 0 {
		close(r.done)
		r.done = nil
	}
}

// watch collects what every rollback does that ends from now until unwatch.
func (r *failSafeRollbacks) watch() (seen *rollbackOutcome) {
	seen = &rollbackOutcome{}
	if r.waiting == nil {
		r.waiting = map[*rollbackOutcome]struct{}{}
	}
	r.waiting[seen] = struct{}{}
	return seen
}

func (r *failSafeRollbacks) unwatch(seen *rollbackOutcome) { delete(r.waiting, seen) }

// expiryRollbackKey marks the context a rollback runs with, so an arm made
// from inside it does not wait for itself. The role and the fabric hooks it
// reaches are the host's code: the context they are handed and hand back is
// the one thing that ties their arm to the rollback it comes from.
type expiryRollbackKey struct{}

// ModuleRequestKey marks expiryRollbackKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (expiryRollbackKey) ModuleRequestKey() {}

// expiryRollback is the value of [expiryRollbackKey]: the rollback of one ended
// fail-safe, or the start of a new one, which closes no session.
type expiryRollback struct {
	once  sync.Once
	close func(ctx context.Context)
}

// closePASESessions closes the PASE sessions of the fail-safe whose rollback
// ctx is of, unless it has: at its first call, so that a session opened while the
// rollback goes on stays. A context of no rollback closes none.
func closePASESessions(ctx context.Context) {
	r, ok := ctx.Value(expiryRollbackKey{}).(*expiryRollback)
	if ok && r.close != nil {
		r.once.Do(func() { r.close(ctx) })
	}
}

// trackRollbackLocked is the rollback of the window w, which ends with this
// hold of g.mu, to run without g.mu: the role's
// ([FailSafeContext].FailSafeExpired), with the session owner's close of the PASE
// sessions right behind the credentials' ([FailSafeControl.RollBackCredentials]),
// so that no participant after them, a network driver among them, keeps the
// sessions' implicit Administer waiting. matter.js closes the PASE session before
// it restores the networks as well: `rollback`,
// packages/protocol/src/common/FailsafeContext.ts:275-318 at 2fc8945be. It is in
// flight from now until it returns. Caller holds g.mu.
func (g *GeneralCommissioning) trackRollbackLocked(w *failSafeWindow) func(ctx context.Context) {
	g.failSafe.rollbacks.begin()
	g.failSafe.rollbacks.ended++
	expiry, role, sessions := w.expiry(), g.failSafeCtx, g.sessions
	return func(ctx context.Context) {
		did := rollbackOutcome{closedPASE: sessions != nil}
		if expiry.AddedFabric != 0 {
			did.fabrics = []datatype.FabricIndex{expiry.AddedFabric}
		}
		defer func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.failSafe.rollbacks.ended--
			g.failSafe.rollbacks.end(did)
		}()
		run := &expiryRollback{}
		if sessions != nil {
			run.close = func(ctx context.Context) { did.sessions = sessions.CloseFailSafeSessions(ctx) }
		}
		ctx = context.WithValue(ctx, expiryRollbackKey{}, run)
		// The sessions close also behind a role that panics — it calls host code —
		// or that rolled no credentials back, so no PASE session keeps its implicit
		// Administer past the fail-safe's end. The panic goes on after.
		defer closePASESessions(ctx)
		role.FailSafeExpired(ctx, expiry)
	}
}

// runFailSafeStart is the role's FailSafeStarting, for an arm that found the
// fail-safe disarmed and took the start into flight: it rolls back what an
// earlier commissioning left pending, and nothing is armed beside it. It runs
// without g.mu; the caller ends the flight, unless the role panics.
func (g *GeneralCommissioning) runFailSafeStart(ctx context.Context, role FailSafeContext) (did rollbackOutcome) {
	returned := false
	defer func() {
		if !returned {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.failSafe.rollbacks.end(rollbackOutcome{})
		}
	}()
	did.fabrics = role.FailSafeStarting(context.WithValue(ctx, expiryRollbackKey{}, &expiryRollback{}))
	returned = true
	return did
}

// errGencommArmRolledBack answers an arm whose own session a rollback it
// settled ended. The IM layer answers it as FAILURE.
var errGencommArmRolledBack = errors.New("core: GeneralCommissioning: the fail-safe this arm found had expired, and its rollback ended the arming session")

// errGencommArmFabricUnsettled answers an arm from the session of a fabric
// whose pending row the new fail-safe's start removed, or could not settle.
// The IM layer answers it as FAILURE.
var errGencommArmFabricUnsettled = errors.New("core: GeneralCommissioning: the arming fabric's row was pending; the new fail-safe context removed the fabric or could not settle its row")

// errGencommClosed answers an arm once the server is closed
// ([FailSafeControl.Close]): the node is stopping, and a fail-safe
// armed then would outlive the expiry its stop ran. The IM layer answers
// it as FAILURE.
var errGencommClosed = errors.New("core: GeneralCommissioning: closed, the node is stopping")

// errGencommArmedForAnotherFabric answers ArmFailSafeFor while the
// fail-safe is armed for another fabric.
var errGencommArmedForAnotherFabric = errors.New("core: GeneralCommissioning: the fail-safe is armed for another fabric")

// errGencommArmWithoutLength answers ArmFailSafeFor with a length of 0.
var errGencommArmWithoutLength = errors.New("core: GeneralCommissioning: a fail-safe is armed for at least a second; ExpireFailSafe ends it")

// settled runs act under g.mu once no end of a fail-safe is half done, in the
// hold that found it so: a window that is due is ended first, its rollback run
// by this caller, and a rollback on another goroutine is waited for — unless
// ctx is a rollback's own, or ends first, which is the error. g.mu is free on
// entry, during both and on return. act's error is returned.
func (g *GeneralCommissioning) settled(ctx context.Context, act func() error) error {
	for {
		unsettled, err := g.actOrSettle(ctx, act)
		if unsettled == nil {
			return err
		}
		if err := unsettled(ctx); err != nil {
			return err
		}
	}
}

// actOrSettle is one hold of [GeneralCommissioning.settled]: act's, or, with
// an end half done, what brings it to its end, to run without g.mu.
func (g *GeneralCommissioning) actOrSettle(ctx context.Context, act func() error) (unsettled func(ctx context.Context) error, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failSafe.due() {
		after := g.endFailSafeLocked(ctx, g.failSafe.window.deadlineEnd())
		return func(ctx context.Context) error {
			after(ctx)
			return nil
		}, nil
	}
	if done := g.failSafe.rollbacks.done; done != nil && ctx.Value(expiryRollbackKey{}) == nil {
		return func(ctx context.Context) error {
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return fmt.Errorf("core: GeneralCommissioning: arm while the expired fail-safe rolls back: %w", ctx.Err())
			}
		}, nil
	}
	return nil, act()
}
