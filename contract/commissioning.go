// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
)

// CommissioningSession is what a commissioning server reaches of the
// session a command arrived on and of the node's PASE sessions: the
// dispatcher hands it to every command through the command's context
// ([WithCommissioningSession]), and the root's OperationalCredentials and
// GeneralCommissioning servers call it at the step the specification
// names, inside their own handling — a host's own server of either
// cluster calls it the same way. A server never learns of the session by
// any other path, and the dispatcher reads no response to act for it.
type CommissioningSession interface {
	// AdoptFabric moves the session the command arrived on onto fabric,
	// the fabric an AddNOC on it has just installed, when that session is a
	// PASE session; the commands that follow on it then have that fabric
	// as their accessing fabric. The session stays a PASE session. A CASE
	// session, or a session that is gone, is left as it is.
	AdoptFabric(fabric datatype.FabricIndex)
	// ClosePASESessions clears every PASE session open now, the one an
	// AddNOC adopted onto a fabric included — at once, without a
	// CloseSession — when a CommissioningComplete has succeeded.
	ClosePASESessions()
}

// commissioningSessionKey is the context key of [WithCommissioningSession].
type commissioningSessionKey struct{}

// WithCommissioningSession returns ctx carrying s for the command it
// serves. The dispatcher stamps it; a host stamps it only to call its own
// server as a command would. A nil s returns ctx unchanged.
func WithCommissioningSession(ctx context.Context, s CommissioningSession) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, commissioningSessionKey{}, s)
}

// CommissioningSessionFromContext is the [CommissioningSession] ctx
// carries, nil when none: a local call, or a dispatcher that wired none.
func CommissioningSessionFromContext(ctx context.Context) CommissioningSession {
	s, _ := ctx.Value(commissioningSessionKey{}).(CommissioningSession)
	return s
}

// FailSafeServer is the capability of a GeneralCommissioning server the
// node needs to end commissioning safely: when its fail-safe ends without
// a CommissioningComplete — its timer, ArmFailSafe with expiry 0, an
// expiry by RevokeCommissioning, the removal of its fabric — it calls the
// session closer, which clears the PASE sessions and returns their ids;
// when a fail-safe context starts or ends it calls the attempt tracker
// (started true, then false). A root endpoint that serves
// GeneralCommissioning with a server lacking it is refused: without the
// closer the commissioning channel's implicit Administer grant would
// outlive the fail-safe.
type FailSafeServer interface {
	SetFailSafeSessionCloser(fn func(ctx context.Context) (closed []datatype.SessionID))
	SetFailSafeAttemptTracker(fn func(ctx context.Context, started bool))
}

// CommissioningWindowServer is the capability of a GeneralCommissioning
// server that answers to the node's commissioning window: it calls
// onCommissioned after a successful CommissioningComplete, which ends the
// window, and asks isOpen whether a window is open (ArmFailSafe over CASE
// answers BusyWithOtherAdmin while one is open and no fail-safe is
// armed). A server lacking it leaves the window to its own timeout.
type CommissioningWindowServer interface {
	SetOnCommissioned(fn func())
	SetIsCommissioningWindowOpen(fn func() bool)
}

// ConfigurationVersionServer is the capability of a BasicInformation
// server whose ConfigurationVersion the node raises when its
// functionality changes: IncreaseConfigurationVersion raises it and
// returns the new value.
type ConfigurationVersionServer interface {
	IncreaseConfigurationVersion() uint32
}
