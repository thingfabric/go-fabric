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

// The order between a fail-safe's end and the next arm (core2 item 1b).
//
// Every path that ends a fail-safe with its expiry hook — the watcher,
// the wire disarm, ExpireFailSafe — disarms under g.mu and runs the hook
// (FailSafeControl.RollBackCredentials: the rollback of a pending
// AddNOC / UpdateNOC) after releasing it. An arm in that gap used to see
// a disarmed fail-safe and fire the fresh-arm hook
// (FailSafeControl.PrepareCredentials), which dropped the pending
// NOC before the rollback read it: the uncommitted fabric stayed. Now the
// rollback is recorded as in flight under the lock it disarms with, and an
// arm settles first: it waits for every rollback in flight, and expires a
// window that is due but whose watcher has not run, before it reads the
// armed state.

// expiryRollbackKey marks the context an expiry hook runs with, so an arm
// made from inside the rollback does not wait for itself.
type expiryRollbackKey struct{}

// ModuleRequestKey marks expiryRollbackKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (expiryRollbackKey) ModuleRequestKey() {}

// trackRollbackLocked is the rollback of the window w, which ends with this
// hold of g.mu: the role's ([FailSafeContext].FailSafeExpired), then the
// session owner's close of the PASE sessions, to run without g.mu. It is
// recorded as in flight now and until it returns; then what it ended is
// counted — the PASE sessions when there is a session owner, the fabric an
// AddNOC of the window added. Caller holds g.mu.
func (g *GeneralCommissioning) trackRollbackLocked(w *failSafeWindow) func(ctx context.Context) {
	if g.expiryRollbacksDone == nil {
		g.expiryRollbacksDone = make(chan struct{})
	}
	g.expiryRollbacks++
	expiry, role, sessions := w.expiry(), g.failSafeCtx, g.sessions
	return func(ctx context.Context) {
		var closed []datatype.SessionID
		defer func() {
			g.mu.Lock()
			if sessions != nil {
				g.rollbackPaseCloses++
			}
			if g.pendingPaseArms > 0 {
				g.rollbackClosedPase = append(g.rollbackClosedPase, closed...)
			}
			if expiry.AddedFabric != 0 {
				if g.rollbackFabricRemovals == nil {
					g.rollbackFabricRemovals = map[datatype.FabricIndex]uint64{}
				}
				g.rollbackFabricRemovals[expiry.AddedFabric]++
			}
			g.expiryRollbacks--
			if g.expiryRollbacks == 0 {
				close(g.expiryRollbacksDone)
				g.expiryRollbacksDone = nil
			}
			g.mu.Unlock()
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

// startFailSafeLocked runs the role's FailSafeStarting when an arm finds the
// fail-safe disarmed, after the wire arm is judged ([GeneralCommissioning.judgeArmLocked]:
// an arm refused BusyWithOtherAdmin runs none) and before it is recorded,
// counted as a rollback in flight — an arm on
// another goroutine waits for it in settleExpiryLocked, so nothing is armed
// while it runs — and adds the fabrics it removed to
// rollbackFabricRemovals. Before, the new context's rollback ran after the
// arm was recorded, outside this accounting: an arm from a fabric whose
// earlier rollback had not landed removed that fabric and left the
// fail-safe armed for it (review II, R2-P2-dr-noc-04). With forSession, an
// arm from sessFabric's session that the rollback removed, or whose row it
// could not roll back and left pending (review II, R2-P2-rr-dev-01), is
// errGencommArmFabricUnsettled. Nothing runs when the fail-safe is armed; a
// closed server, before the role's start or after it, is
// errGencommClosed. Caller holds g.mu; it is held again on return, and
// released in between.
func (g *GeneralCommissioning) startFailSafeLocked(ctx context.Context, sessFabric datatype.FabricIndex, forSession bool) error {
	// The arm's closed check ran before the settle released the lock, and
	// the hook releases it again: Close may have run in either gap, and
	// from Close on no arm is taken (R2-C2-conc-1002).
	if g.failSafe.closed {
		return errGencommClosed
	}
	if g.failSafe.window != nil {
		return nil
	}
	removals := g.rollbackFabricRemovals[sessFabric]
	g.runFailSafeStartingLocked(ctx, g.failSafeCtx.FailSafeStarting)
	if g.failSafe.closed {
		return errGencommClosed
	}
	if forSession && sessFabric != 0 && g.rollbackFabricRemovals[sessFabric] != removals {
		return errGencommArmFabricUnsettled
	}
	return nil
}

// runFailSafeStartingLocked runs hook outside g.mu as a rollback in flight
// and accounts the fabrics it returns — those it removed and those whose
// pending row it left — as rollbackFabricRemovals. Caller holds g.mu; it is held again on
// return — on a panic of the hook too.
func (g *GeneralCommissioning) runFailSafeStartingLocked(ctx context.Context, hook func(ctx context.Context) []datatype.FabricIndex) {
	if g.expiryRollbacksDone == nil {
		g.expiryRollbacksDone = make(chan struct{})
	}
	g.expiryRollbacks++
	g.mu.Unlock()
	var removed []datatype.FabricIndex
	defer func() {
		g.mu.Lock()
		for _, idx := range removed {
			if g.rollbackFabricRemovals == nil {
				g.rollbackFabricRemovals = map[datatype.FabricIndex]uint64{}
			}
			g.rollbackFabricRemovals[idx]++
		}
		g.expiryRollbacks--
		if g.expiryRollbacks == 0 {
			close(g.expiryRollbacksDone)
			g.expiryRollbacksDone = nil
		}
	}()
	removed = hook(context.WithValue(ctx, expiryRollbackKey{}, true))
}

// settledExpiry is what settleExpiryLocked expired itself: the window the
// arm found due, and what its rollback ends.
type settledExpiry struct {
	expired bool
	// removed is the fabric the window's AddNOC added, which its rollback
	// removes; 0 for none.
	removed datatype.FabricIndex
	// pasesClosed: the rollback ran the session closer, which ends every
	// PASE session (the bridge wires the closer,
	// bridge/pase_close.go).
	pasesClosed bool
}

// endedSession reports whether the rollback settleExpiryLocked ran itself
// ended the session of an arm from sessFabric (0: a PASE session): every
// PASE session when the session closer ran, and a CASE session of the
// fabric the window's AddNOC added, which the rollback removed. A fail-safe
// armed for such a session would be armed for nobody: until it expires,
// OpenCommissioningWindow answers Busy and every other admin's ArmFailSafe
// BusyWithOtherAdmin (review II, R2-P1-dr-sec-03).
func (s settledExpiry) endedSession(sessFabric datatype.FabricIndex) bool {
	if !s.expired {
		return false
	}
	if sessFabric == 0 {
		return s.pasesClosed
	}
	return s.removed == sessFabric
}

// errGencommArmRolledBack answers an arm whose own session the rollback of
// the due window it settled ended. The IM layer answers it as FAILURE.
var errGencommArmRolledBack = errors.New("core: GeneralCommissioning: the fail-safe this arm found had expired, and its rollback ended the arming session")

// errGencommArmFabricUnsettled answers an arm from a fabric's session on a
// disarmed fail-safe whose new context's start rolled back that fabric's
// pending row — removing the fabric — or could not roll it back and left
// it pending (review II, N-findev-1). The IM layer answers it as FAILURE.
var errGencommArmFabricUnsettled = errors.New("core: GeneralCommissioning: the arming fabric's row was pending; the new fail-safe context removed the fabric or could not settle its row")

// errGencommClosed answers an arm once the server is closed
// ([FailSafeControl.Close]): the node is stopping, and a fail-safe
// armed then would outlive the expiry its stop ran. The IM layer answers
// it as FAILURE.
var errGencommClosed = errors.New("core: GeneralCommissioning: closed, the node is stopping")

// errGencommArmedForAnotherFabric answers ArmFailSafeFor while the
// fail-safe is armed for another fabric (review II, R2-P6-fsm-1017).
var errGencommArmedForAnotherFabric = errors.New("core: GeneralCommissioning: the fail-safe is armed for another fabric")

// settleArmLocked is settleExpiryLocked for an arm from sessFabric's
// session: errGencommArmRolledBack when a rollback it settled ended that
// session — one it ran itself over a due window, or one in flight on
// another goroutine that it waited for (review II, R2-P1-rw-05). A
// rollback that finishes while the arm waits ran its PASE close or its
// fabric removal after the arm's session existed. It starts no new
// fail-safe context: the caller judges the arm first and then runs
// startFailSafeLocked, which refuses an arm whose fabric that start
// removed. Caller holds g.mu, as for settleExpiryLocked.
//
// paseSession names the arming PASE session (ArmOnPaseSession; 0 unnamed):
// a named session is refused by the session closer's close only when that
// close named it (review II, R2-P2-comm-11).
func (g *GeneralCommissioning) settleArmLocked(ctx context.Context, sessFabric datatype.FabricIndex, paseSession datatype.SessionID) error {
	// A closed server arms nothing: the node is stopping, and the
	// fail-safe its stop expired is not armed again behind it.
	if g.failSafe.closed {
		return errGencommClosed
	}
	paseCloses, removals := g.rollbackPaseCloses, g.rollbackFabricRemovals[sessFabric]
	named := sessFabric == 0 && paseSession != 0
	start := len(g.rollbackClosedPase)
	if named {
		g.pendingPaseArms++
		defer func() {
			g.pendingPaseArms--
			if g.pendingPaseArms == 0 {
				g.rollbackClosedPase = nil
			}
		}()
	}
	settled, err := g.settleExpiryLocked(ctx)
	if err != nil {
		return err
	}
	if g.failSafe.closed { // closed while the settle released the lock (R2-C2-conc-1002)
		return errGencommClosed
	}
	switch {
	case named:
		// Only the closer's named closes count; a close that did not name
		// this session leaves it free to arm.
		if slices.Contains(g.rollbackClosedPase[start:], paseSession) {
			return errGencommArmRolledBack
		}
	case settled.endedSession(sessFabric):
		return errGencommArmRolledBack
	case (sessFabric == 0 && g.rollbackPaseCloses != paseCloses) || (sessFabric != 0 && g.rollbackFabricRemovals[sessFabric] != removals):
		return errGencommArmRolledBack
	}
	return nil
}

// settleExpiryLocked returns once no fail-safe expiry is left half done: a
// window that is armed but due is expired here, its hook run by this
// caller, and a rollback running on another goroutine is waited for —
// unless ctx is that rollback's own, or ctx ends first, which is the
// error. It reports the window it expired itself. Caller holds g.mu; it is
// held again on return — on a panic of the rollback too, so the caller's
// deferred unlock frees it (review II, R2-P2-rr-dev-03) — and released in
// between.
func (g *GeneralCommissioning) settleExpiryLocked(ctx context.Context) (settledExpiry, error) {
	inRollback := ctx.Value(expiryRollbackKey{}) != nil
	var settled settledExpiry
	for {
		if g.failSafe.due() {
			w := g.failSafe.window
			settled = settledExpiry{expired: true, removed: w.addedFabric(), pasesClosed: g.sessions != nil}
			after := g.endFailSafeLocked(w.deadlineEnd())
			func() {
				g.mu.Unlock()
				defer g.mu.Lock()
				after(ctx)
			}()
			continue
		}
		done := g.expiryRollbacksDone
		if done == nil || inRollback {
			return settled, nil
		}
		g.mu.Unlock()
		select {
		case <-done:
			g.mu.Lock()
		case <-ctx.Done():
			g.mu.Lock()
			return settled, fmt.Errorf("core: GeneralCommissioning: arm while the expired fail-safe rolls back: %w", ctx.Err())
		}
	}
}
