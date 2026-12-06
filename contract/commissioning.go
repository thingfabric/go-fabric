// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
)

// CommissioningSession is what the root's OperationalCredentials server
// reaches of the session a command arrived on: the dispatcher hands it to
// a command of OperationalCredentials on endpoint 0, addressed by a
// concrete path or by a wildcard endpoint that resolves to endpoint 0 —
// and to no other command, the same command on another endpoint included
// — through the command's context ([WithCommissioningSession]),
// and the server calls it at the step the specification names, inside its
// own handling; a host's own OperationalCredentials server calls it the
// same way. A server never learns of the session by any other path, and
// the dispatcher reads no response to act for it.
type CommissioningSession interface {
	// AdoptFabric moves the session the command arrived on onto fabric,
	// the fabric an AddNOC on it has just installed, when that session is a
	// PASE session; the commands that follow on it then have that fabric
	// as their accessing fabric. The session stays a PASE session. A CASE
	// session, or a session that is gone, is left as it is, without an
	// error. A fabric the node does not hold is refused with an error,
	// and the session is left as it is.
	AdoptFabric(fabric datatype.FabricIndex) error
}

// commissioningSessionKey is the context key of [WithCommissioningSession].
type commissioningSessionKey struct{}

// WithCommissioningSession returns ctx carrying s for the command it
// serves. The dispatcher stamps it for a command of OperationalCredentials
// on endpoint 0; a host stamps it only to call its own server as such a
// command would. A nil s returns ctx unchanged.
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

// GeneralCommissioningServer is the capability of a GeneralCommissioning
// server the node needs to end a commissioning safely, in one piece: a
// root endpoint that serves GeneralCommissioning with a server lacking it
// is refused, and nothing is attached. The node wires five things into it:
//
//   - the fail-safe's session closer: when the fail-safe ends without a
//     CommissioningComplete — its timer, ArmFailSafe with expiry 0, an
//     expiry by RevokeCommissioning, the removal of its fabric — the
//     server calls it, which clears the PASE sessions and returns their
//     ids; without it the commissioning channel's implicit Administer
//     grant would outlive the fail-safe;
//   - the attempt tracker: when a fail-safe context starts or ends the
//     server calls it (started true, then false), which counts a failed
//     commissioning attempt of the window the fail-safe was armed in;
//   - the commissioned hook: after a successful CommissioningComplete the
//     server calls it, which ends the commissioning window;
//   - the window predicate: the server asks it whether a commissioning
//     window is open (ArmFailSafe over CASE answers BusyWithOtherAdmin
//     while one is open and no fail-safe is armed);
//   - the completion's session closer: after a successful
//     CommissioningComplete, after the commissioned hook and before the
//     response goes out, the server calls it, which clears every PASE
//     session open then, the one an AddNOC adopted onto a fabric included,
//     at once and without a CloseSession.
//
// The window hooks are wired when the node has a commissioning window;
// the closers and the tracker always.
type GeneralCommissioningServer interface {
	SetFailSafeSessionCloser(fn func(ctx context.Context) (closed []datatype.SessionID))
	SetFailSafeAttemptTracker(fn func(ctx context.Context, started bool))
	SetOnCommissioned(fn func())
	SetIsCommissioningWindowOpen(fn func() bool)
	SetCommissioningCompleteSessionCloser(fn func())
}

// ConfigurationVersionServer is the capability of a BasicInformation
// server whose ConfigurationVersion the node raises when its
// functionality changes: IncreaseConfigurationVersion raises it and
// returns the new value.
type ConfigurationVersionServer interface {
	IncreaseConfigurationVersion() uint32
}
