// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"errors"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
)

// FailSafeContext is the role the party that composes a
// [GeneralCommissioning] server plays in its fail-safe: what starts a new
// fail-safe context, what commits it at CommissioningComplete and what
// rolls it back when it expires. It is a constructor parameter
// ([GeneralCommissioningConfig].FailSafeContext), required, and no setter
// replaces it: the rollback is the composing party's, never a later
// caller's. The node facade plays it with OperationalCredentials' pending
// state and the network commissioning servers behind it.
//
// The name is matter.js's — its FailsafeContext is one typed object both
// servers reach (packages/protocol/src/common/FailsafeContext.ts:39, the
// node's ServerNodeFailsafeContext registered once in the environment,
// packages/node/src/behaviors/general-commissioning/ServerNodeFailsafeContext.ts:36);
// the method set is this module's own: the hooks the server calls.
//
// The server calls the role's methods without its lock held; a method may
// read the server, and the expiry may arm it again.
type FailSafeContext interface {
	// BindFailSafe hands the role the control of the fail-safe of the
	// server built with it ([FailSafeControl]): the operations on it no
	// one else reaches. [NewGeneralCommissioning] calls it once, before it
	// returns, and never again.
	BindFailSafe(c *FailSafeControl)
	// FailSafeStarting runs when an arm finds the fail-safe disarmed,
	// before the arm is judged and recorded: the start of a new fail-safe
	// context, which rolls back what an earlier fail-safe left pending. It
	// returns the fabrics that rollback removed and those whose pending row
	// it could not roll back; an arm from the session of one arms nothing
	// and fails (review II, R2-P2-dr-noc-04, R2-P2-rr-dev-01). It runs as a
	// fail-safe's rollback does: another arm waits for it.
	FailSafeStarting(ctx context.Context) (removedFabrics []datatype.FabricIndex)
	// FailSafeCommit is CommissioningComplete's durable commit: it runs
	// complete with everything the commit must not interleave with held
	// off, and hands it commit, the last fallible write of the
	// commissioning; a commit error must leave what it wrote undone. A nil
	// commit writes nothing beyond the terms acceptance.
	FailSafeCommit(ctx context.Context, complete func(commit func(ctx context.Context) error))
	// FailSafeExpired runs when the fail-safe ends without a
	// CommissioningComplete — its timer, an ArmFailSafe with expiry 0,
	// [FailSafeControl.ExpireFailSafe] and its siblings — after the
	// fail-safe is disarmed and before the PASE sessions close (the
	// session closer of [GeneralCommissioning.AttachCommissioningSessions]).
	// ctx is the expiring command's context, or — on the timer — the
	// context of the ArmFailSafe that armed the fail-safe.
	FailSafeExpired(ctx context.Context, e FailSafeExpiry)
}

// FailSafeControl is the control of one [GeneralCommissioning] server's
// fail-safe: the operations that expire it, arm it outside an ArmFailSafe
// command, re-stamp it and reset the terms with the last fabric. Only the
// role the server was built with receives it ([FailSafeContext].BindFailSafe),
// and the role hands it to the OperationalCredentials server it composes
// ([OpcredsConfig].FailSafe) — so these operations are no exported method
// of the server a host reaches through the node's root.
type FailSafeControl struct {
	// state is what OperationalCredentials reads and re-stamps: the server,
	// or a fixed port a test stands in with.
	state failSafeState
	// g is the server's fail-safe operations; nil for a fixed port. An
	// interface, not the server: the control is a handle on the server's
	// fail-safe, never an owner of its watch timer, which the server's
	// Close ends (script/quiescecheck).
	g failSafeOperator
	// creds is the OperationalCredentials server built with this control
	// ([OpcredsConfig].FailSafe): its pending state is what the role
	// starts, commits and rolls back through the control. Set once, by
	// [NewOperationalCredentials].
	creds atomic.Pointer[OperationalCredentials]
}

// failSafeOperator is what the control operates on: the fail-safe of a
// [GeneralCommissioning] server.
type failSafeOperator interface {
	armFailSafeFor(ctx context.Context, seconds uint32, fabricIndex datatype.FabricIndex, forSession bool, paseSession datatype.SessionID) error
	armOnPaseSession(ctx context.Context, sessionID datatype.SessionID) error
	expireFailSafe(ctx context.Context)
	expireFailSafeArmedOverPASE(ctx context.Context)
	expireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID)
	expireFailSafeOnPASEClosed(ctx context.Context)
	close(ctx context.Context) error
	fabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex)
	lastFabricRemoved(ctx context.Context) error
	restoreTermsAcceptance(ctx context.Context) error
}

// failSafeState is the fail-safe as OperationalCredentials reaches it.
type failSafeState interface {
	FailSafeFabric() (fabricIndex datatype.FabricIndex, armed bool)
	setCurrentFabric(idx datatype.FabricIndex)
}

// errNoFailSafeContext answers [NewGeneralCommissioning] without a role.
var errNoFailSafeContext = errors.New("core: GeneralCommissioning: FailSafeContext is required: without it no fail-safe rolls back")

// errNoFailSafeControl answers [NewOperationalCredentials] without the
// fail-safe's control.
var errNoFailSafeControl = errors.New("core: OperationalCredentials: FailSafe is required: the NOC commands run only inside the fail-safe, and AddNOC re-stamps it")

// valid reports whether c controls a fail-safe.
func (c *FailSafeControl) valid() bool { return c != nil && c.state != nil }

// FailSafeFabric reports whether the fail-safe is armed and, when it is,
// for which fabric ([GeneralCommissioning.FailSafeFabric]). A zero
// control reads as disarmed.
func (c *FailSafeControl) FailSafeFabric() (fabricIndex datatype.FabricIndex, armed bool) {
	if !c.valid() {
		return 0, false
	}
	return c.state.FailSafeFabric()
}

// FailSafeArmed reports whether the fail-safe is armed
// ([GeneralCommissioning.FailSafeArmed]).
func (c *FailSafeControl) FailSafeArmed() bool {
	_, armed := c.FailSafeFabric()
	return armed
}

// SetCurrentFabric re-stamps the armed fail-safe with the fabric AddNOC
// just installed, so the expiry reports it as [FailSafeExpiry].AddedFabric
// and CommissioningComplete's ownership check is plain equality (Matter
// §11.18.6.16; chip OperationalCredentialsCluster.cpp:558 at 6170af84,
// SetAddNocCommandInvoked; matter.js packages/protocol/src/common/
// FailsafeContext.ts:255-264 at effbe2151). OperationalCredentials calls it. It does
// nothing while no fail-safe is armed: a fail-safe that expired before the
// re-stamp has already reported its expiry, and its rollback removes the
// AddNOC's pending row all the same (review II, R2-P6-fsm-1024).
func (c *FailSafeControl) SetCurrentFabric(idx datatype.FabricIndex) {
	if c.valid() {
		c.state.setCurrentFabric(idx)
	}
}

// ArmFailSafeFor arms the fail-safe for seconds on behalf of fabricIndex
// (0: a PASE session), outside any ArmFailSafe command; seconds 0 disarms
// it without its rollback. A fail-safe armed for another fabric is
// refused with an error and left as it is; the Breadcrumb is kept. Opening
// a commissioning window no longer calls it (owner decision 47).
func (c *FailSafeControl) ArmFailSafeFor(ctx context.Context, seconds uint32, fabricIndex datatype.FabricIndex) error {
	if c.g == nil {
		return errNoServer
	}
	return c.g.armFailSafeFor(ctx, seconds, fabricIndex, false, 0)
}

// ArmOnPaseSession arms the fail-safe for 60 s when the bridge receives
// the new PASE session sessionID ([GeneralCommissioning.armOnPaseSession]).
func (c *FailSafeControl) ArmOnPaseSession(ctx context.Context, sessionID datatype.SessionID) error {
	if c.g == nil {
		return errNoServer
	}
	return c.g.armOnPaseSession(ctx, sessionID)
}

// ExpireFailSafe expires an armed fail-safe at once, with the rollback its
// timeout runs ([GeneralCommissioning.expireFailSafe]).
func (c *FailSafeControl) ExpireFailSafe(ctx context.Context) {
	if c.g != nil {
		c.g.expireFailSafe(ctx)
	}
}

// ExpireFailSafeArmedOverPASE is ExpireFailSafe for a fail-safe armed over
// a PASE session only ([GeneralCommissioning.expireFailSafeArmedOverPASE]);
// RevokeCommissioning uses it.
func (c *FailSafeControl) ExpireFailSafeArmedOverPASE(ctx context.Context) {
	if c.g != nil {
		c.g.expireFailSafeArmedOverPASE(ctx)
	}
}

// ExpireFailSafeOfPASESession is ExpireFailSafeArmedOverPASE for the
// fail-safe the PASE session id armed: one another session armed stays,
// also when id has extended it since, and so does one whose arm named no
// session.
func (c *FailSafeControl) ExpireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID) {
	if c.g != nil {
		c.g.expireFailSafeOfPASESession(ctx, id)
	}
}

// ExpireFailSafeOnPASEClosed ends a fail-safe armed over a PASE session
// the peer closed with CloseSession
// ([GeneralCommissioning.expireFailSafeOnPASEClosed]); the bridge calls it.
func (c *FailSafeControl) ExpireFailSafeOnPASEClosed(ctx context.Context) {
	if c.g != nil {
		c.g.expireFailSafeOnPASEClosed(ctx)
	}
}

// FabricRemoved expires the fail-safe armed for fabricIndex, a fabric
// whose row is gone ([GeneralCommissioning.fabricRemoved]).
func (c *FailSafeControl) FabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if c.g != nil {
		c.g.fabricRemoved(ctx, fabricIndex)
	}
}

// LastFabricRemoved resets the terms-and-conditions acceptance once the
// node's last fabric is gone ([GeneralCommissioning.lastFabricRemoved]).
func (c *FailSafeControl) LastFabricRemoved(ctx context.Context) error {
	if c.g == nil {
		return errNoServer
	}
	return c.g.lastFabricRemoved(ctx)
}

// RestoreTermsAcceptance reads the committed terms acceptance from the
// server's store ([GeneralCommissioning.restoreTermsAcceptance]).
func (c *FailSafeControl) RestoreTermsAcceptance(ctx context.Context) error {
	if c.g == nil {
		return errNoServer
	}
	return c.g.restoreTermsAcceptance(ctx)
}

// Close ends the fail-safe's expiry watcher and waits for every expiry
// rollback in flight ([GeneralCommissioning.close]): from then on no
// deadline expires the fail-safe and no arm is taken. The node calls it
// at its stop, before its store goes. It is the control's, not the
// server's — a host that reaches the server through the node's root
// cannot stop the watcher of a fail-safe the facade armed (Fable W6 H3).
// A control that stands for no server closes nothing.
func (c *FailSafeControl) Close(ctx context.Context) error {
	if c.g == nil {
		return nil
	}
	return c.g.close(ctx)
}

// errCredentialsBound answers [NewOperationalCredentials] with a control
// another OperationalCredentials server was built with.
var errCredentialsBound = errors.New("core: OperationalCredentials: the FailSafe control belongs to another OperationalCredentials server")

// bindCredentials makes o the OperationalCredentials server whose pending
// state the control starts, commits and rolls back. One server per
// control: a second one is refused.
func (c *FailSafeControl) bindCredentials(o *OperationalCredentials) error {
	if c.creds.CompareAndSwap(nil, o) || c.creds.Load() == o {
		return nil
	}
	return errCredentialsBound
}

// PrepareCredentials is the credentials' part of a fresh fail-safe's
// start ([FailSafeContext].FailSafeStarting): the OperationalCredentials
// server built with this control rolls back what an earlier fail-safe
// left pending and returns the fabrics the new one must not be armed for
// ([OperationalCredentials] prepareFreshFailSafe). Without such a server
// it does nothing.
func (c *FailSafeControl) PrepareCredentials(ctx context.Context) (removedFabrics []datatype.FabricIndex) {
	if o := c.creds.Load(); o != nil {
		return o.prepareFreshFailSafe(ctx)
	}
	return nil
}

// CommitCredentials is the credentials' part of CommissioningComplete's
// durable commit ([FailSafeContext].FailSafeCommit): it runs complete with
// the commit of the fabric row the fail-safe's AddNOC or UpdateNOC wrote
// ([OperationalCredentials] commitFailSafe). Without such a server
// complete runs with a nil commit: there is no row to commit.
func (c *FailSafeControl) CommitCredentials(ctx context.Context, complete func(commit func(ctx context.Context) error)) {
	if o := c.creds.Load(); o != nil {
		o.commitFailSafe(ctx, complete)
		return
	}
	complete(nil)
}

// RollBackCredentials is the credentials' part of the fail-safe's expiry
// ([FailSafeContext].FailSafeExpired): the fail-safe context goes and
// every fabric row the store lists as pending is rolled back
// ([OperationalCredentials] onFailSafeExpiry). Without such a server it
// does nothing.
func (c *FailSafeControl) RollBackCredentials(ctx context.Context, fabricIndex datatype.FabricIndex) {
	if o := c.creds.Load(); o != nil {
		o.onFailSafeExpiry(ctx, fabricIndex)
	}
}

// errNoServer answers an operation of a control that stands for no server.
var errNoServer = errors.New("core: FailSafeControl: no GeneralCommissioning server behind this control")
