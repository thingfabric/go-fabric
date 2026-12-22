// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
// ([GeneralCommissioning.settleArmLocked]): it ends a window that is due
// but whose watcher has not run, waits for every rollback in flight, and
// learns whether one of them ended the session it arms for.

// failSafeRollbacks counts the rollbacks in flight and what the finished
// ones ended. The server's mu guards it.
type failSafeRollbacks struct {
	// running rollbacks; done is closed when the last returns, nil while
	// none runs.
	running int
	done    chan struct{}
	// paseCloses counts the rollbacks that ran the session owner's close of
	// the PASE sessions, removals by fabric those that removed it or could
	// not settle its row. An arm compares them across its wait.
	paseCloses uint64
	removals   map[datatype.FabricIndex]uint64
	// closedPASE are the PASE sessions those closes named, in order, kept
	// while an arm for a named session waits (waiting counts them).
	closedPASE []datatype.SessionID
	waiting    int
}

// begin takes a rollback into flight.
func (r *failSafeRollbacks) begin() {
	if r.done == nil {
		r.done = make(chan struct{})
	}
	r.running++
}

// end takes one out of flight and wakes the arms when it was the last.
func (r *failSafeRollbacks) end() {
	r.running--
	if r.running == 0 {
		close(r.done)
		r.done = nil
	}
}

// removed notes that a rollback removed fabric or left its row pending.
func (r *failSafeRollbacks) removed(fabric datatype.FabricIndex) {
	if r.removals == nil {
		r.removals = map[datatype.FabricIndex]uint64{}
	}
	r.removals[fabric]++
}

// expiryRollbackKey marks the context a rollback runs with, so an arm made
// from inside it does not wait for itself.
type expiryRollbackKey struct{}

// ModuleRequestKey marks expiryRollbackKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (expiryRollbackKey) ModuleRequestKey() {}

// trackRollbackLocked is the rollback of the window w, which ends with this
// hold of g.mu: the role's ([FailSafeContext].FailSafeExpired), then the
// session owner's close of the PASE sessions, to run without g.mu. It is in
// flight from now until it returns. Caller holds g.mu.
func (g *GeneralCommissioning) trackRollbackLocked(w *failSafeWindow) func(ctx context.Context) {
	g.failSafe.rollbacks.begin()
	expiry, role, sessions := w.expiry(), g.failSafeCtx, g.sessions
	return func(ctx context.Context) {
		var closed []datatype.SessionID
		defer func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			r := &g.failSafe.rollbacks
			if sessions != nil {
				r.paseCloses++
			}
			if r.waiting > 0 {
				r.closedPASE = append(r.closedPASE, closed...)
			}
			if expiry.AddedFabric != 0 {
				r.removed(expiry.AddedFabric)
			}
			r.end()
		}()
		ctx = context.WithValue(ctx, expiryRollbackKey{}, true)
		// The sessions close even when the role panics — its participants
		// are host code — so no PASE session keeps its implicit Administer
		// past the fail-safe's end. The panic goes on after.
		if sessions != nil {
			defer func() { closed = sessions.CloseFailSafeSessions(ctx) }()
		}
		role.FailSafeExpired(ctx, expiry)
	}
}

// startFailSafeLocked runs the role's FailSafeStarting for the arm a, when
// the fail-safe is disarmed: it rolls back what an earlier commissioning
// left pending, and counts as a rollback in flight itself, so nothing is
// armed beside it. An arm for the session of a fabric it removed, or whose
// row it had to leave pending, is errGencommArmFabricUnsettled: the window
// would be armed for a row no command of it wrote. Caller holds g.mu, which
// is free while the role runs and held again on return, on a panic of the
// role too.
func (g *GeneralCommissioning) startFailSafeLocked(ctx context.Context, a failSafeArm) error {
	if g.failSafe.window != nil {
		return nil
	}
	r := &g.failSafe.rollbacks
	removals := r.removals[a.fabric]
	func() {
		r.begin()
		g.mu.Unlock()
		var removed []datatype.FabricIndex
		defer func() {
			g.mu.Lock()
			for _, fabric := range removed {
				r.removed(fabric)
			}
			r.end()
		}()
		removed = g.failSafeCtx.FailSafeStarting(context.WithValue(ctx, expiryRollbackKey{}, true))
	}()
	// The server may have closed while the lock was free.
	if g.failSafe.closed {
		return errGencommClosed
	}
	if a.forSession() && a.fabric != 0 && r.removals[a.fabric] != removals {
		return errGencommArmFabricUnsettled
	}
	return nil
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

// settleArmLocked settles what an earlier fail-safe left
// ([GeneralCommissioning.settleExpiryLocked]) for the arm a. A closed server
// arms nothing, whether it closed before or during the wait. An arm for a
// session that exists is refused, errGencommArmRolledBack, when a rollback
// it settled ended that session, on this goroutine or another: the window
// would be armed for nobody, and until its deadline every other
// administrator's ArmFailSafe and every window would be Busy.
//
// The arm of a new PASE session names it, so only a close that named the
// same session counts. The command does not: it runs in an interaction on
// its session, whose close waits for the response, and every close of the
// PASE sessions ends it. Caller holds g.mu, which is free while it waits.
func (g *GeneralCommissioning) settleArmLocked(ctx context.Context, a failSafeArm) error {
	if g.failSafe.closed {
		return errGencommClosed
	}
	r := &g.failSafe.rollbacks
	paseCloses, removals, start := r.paseCloses, r.removals[a.fabric], len(r.closedPASE)
	named := a.via == failSafeByPASE && a.paseSession != 0
	if named {
		r.waiting++
		defer func() {
			r.waiting--
			if r.waiting == 0 {
				r.closedPASE = nil
			}
		}()
	}
	if err := g.settleExpiryLocked(ctx); err != nil {
		return err
	}
	var ended bool
	switch {
	case g.failSafe.closed:
		return errGencommClosed
	case !a.forSession():
	case named:
		ended = slices.Contains(r.closedPASE[start:], a.paseSession)
	case a.fabric == 0:
		ended = r.paseCloses != paseCloses
	default:
		ended = r.removals[a.fabric] != removals
	}
	if ended {
		return errGencommArmRolledBack
	}
	return nil
}

// settleExpiryLocked returns once no end of a fail-safe is half done: a
// window that is due is ended here, its rollback run by this caller, and a
// rollback on another goroutine is waited for — unless ctx is a rollback's
// own, or ends first, which is the error. Caller holds g.mu, which is free
// meanwhile and held again on return, on a panic of the rollback too.
func (g *GeneralCommissioning) settleExpiryLocked(ctx context.Context) error {
	inRollback := ctx.Value(expiryRollbackKey{}) != nil
	for {
		if g.failSafe.due() {
			after := g.endFailSafeLocked(g.failSafe.window.deadlineEnd())
			func() {
				g.mu.Unlock()
				defer g.mu.Lock()
				after(ctx)
			}()
			continue
		}
		done := g.failSafe.rollbacks.done
		if done == nil || inRollback {
			return nil
		}
		g.mu.Unlock()
		select {
		case <-done:
			g.mu.Lock()
		case <-ctx.Done():
			g.mu.Lock()
			return fmt.Errorf("core: GeneralCommissioning: arm while the expired fail-safe rolls back: %w", ctx.Err())
		}
	}
}
