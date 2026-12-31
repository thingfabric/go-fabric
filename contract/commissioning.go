// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import (
	"context"
	"errors"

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

// ModuleRequestKey marks commissioningSessionKey as a module-owned context key
// (internal/hostcall.RequestKey): a host call's entry masks it.
func (commissioningSessionKey) ModuleRequestKey() {}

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
// is refused, and nothing is attached. The bridge attaches one port to it
// ([CommissioningSessions]); the server keeps the first port it is given
// for its lifetime — the same port again is a no-op, another one is
// [ErrCommissioningSessionsAttached] — so no later caller detaches what
// closes the commissioning channel's sessions. "The same" is equality of
// the two interface values: a port of a type that is not comparable (a
// struct with a func, slice or map field) is never the same, so pass a
// pointer, as the bridge does.
type GeneralCommissioningServer interface {
	AttachCommissioningSessions(s CommissioningSessions) error
}

// ErrCommissioningSessionsAttached is what
// [GeneralCommissioningServer].AttachCommissioningSessions answers for a
// port other than the one attached already; the attached one stays.
var ErrCommissioningSessionsAttached = errors.New("contract: the GeneralCommissioning server has a CommissioningSessions port attached already; it is not replaced")

// CommissioningSessions is the session owner's port a GeneralCommissioning
// server calls ([GeneralCommissioningServer]); the bridge provides it.
type CommissioningSessions interface {
	// CloseFailSafeSessions is the fail-safe's session closer: when the
	// fail-safe ends without a CommissioningComplete — its timer,
	// ArmFailSafe with expiry 0, an expiry by RevokeCommissioning, the
	// removal of its fabric — the server calls it once in the fail-safe's
	// rollback, when the credentials are rolled back, and it clears the PASE sessions and returns their ids;
	// without it the commissioning channel's implicit Administer grant
	// would outlive the fail-safe.
	CloseFailSafeSessions(ctx context.Context) (closed []datatype.SessionID)
	// TrackFailSafeAttempt is the attempt tracker: when a fail-safe
	// context starts (started true) and when the server closes (false) the
	// server calls it, under its lock, which counts a failed commissioning
	// attempt of the window the fail-safe was armed in. It must not call
	// back into the server.
	TrackFailSafeAttempt(ctx context.Context, started bool)
	// EndCommissioning ends the commissioning window after a successful
	// CommissioningComplete, after the commissioning-complete callbacks.
	EndCommissioning()
	// CommissioningWindowOpen reports whether a commissioning window is
	// open (ArmFailSafe over CASE answers BusyWithOtherAdmin while one is
	// open and no fail-safe is armed). The server asks it under its lock.
	CommissioningWindowOpen() bool
	// CloseCommissioningSessions is the completion's session closer: after
	// a successful CommissioningComplete, after EndCommissioning and before
	// the response goes out, the server calls it, which clears every PASE
	// session open then, the one an AddNOC adopted onto a fabric included,
	// at once and without a CloseSession.
	CloseCommissioningSessions()
}

// ConfigurationVersionServer is the capability of a BasicInformation
// server whose ConfigurationVersion the node raises when its
// functionality changes: IncreaseConfigurationVersion raises it and
// returns the new value. ctx is the context of the host call that
// raises it (the node's, entered as the module's host-call entry enters
// a host call: cancel-free, no module request value); the change is
// reported under it.
type ConfigurationVersionServer interface {
	IncreaseConfigurationVersion(ctx context.Context) uint32
}
