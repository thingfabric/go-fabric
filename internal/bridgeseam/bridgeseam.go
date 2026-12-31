// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package bridgeseam carries the one-way seams through which packages of
// this module reach bridge internals that are not public API: the
// bridge/bridgetest support package (test support) and node's internal
// tests.
//
// Direction of the edge: package bridge installs the resolvers below from
// its init; bridgetest and node's tests read them. The seam exists because
// Go has no visibility level between "exported to every consumer" and "this
// package only" — and bridgetest is necessarily another package than
// bridge. Without the seam, every affordance bridgetest offers would have
// to be a method on bridge.Bridge, i.e. production API that exists only to
// serve tests.
//
// The seam is module-internal, so it cannot itself become a consumer-visible
// surface: an external module can import bridgetest and nothing else.
//
// Form R (one resolver per subject type): this package must not import
// bridge — bridge imports this one to install the resolvers, and the
// reverse edge would close an import cycle — so a resolver takes its
// subject as any, asserts it once, and returns a view typed over lower
// packages. A subject of another type is a build defect and panics in the
// resolver; the callers hold the typed value and check nil themselves.
package bridgeseam

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport"
)

// Bridge is the test-support view of a *bridge.Bridge.
type Bridge interface {
	// AckPumpTick runs one iteration of the bridge's ACK-pump tick — the
	// due StandaloneAcks, the outbound-reliable retransmits, and the
	// timed-deadline sweep — and reports how many StandaloneAck datagrams
	// it emitted. Unlike the long-running pump it resolves the trackers
	// per call, so a caller that wires a tracker after Start still drives
	// it.
	AckPumpTick(now time.Time) int
	// ServeConn returns the bridge's own receiver of the Matter messages
	// of c — a connection of a transport the bridge does not listen on
	// itself, such as the BTP peripheral of controller/ble/bletest — the
	// one its BLE transport serves each central's session with: deliver
	// hands one complete message to the transport-neutral receive path, in
	// delivery order, each once its predecessor returned or released its
	// turn, replies going back on c; closeConn stops delivering and evicts
	// every session bound to c, as a dropped TCP connection does; wait
	// waits for the delivered messages' handlers. c must not be nil.
	ServeConn(c transport.Conn) (deliver func(msg []byte), closeConn, wait func())
	// SubscriptionPersistence reads the subscription persistence's state:
	// whether it is on (Bridge.SetSubscriptionPersistence) and how many
	// subscriptions of the previous run wait for their re-establishment.
	SubscriptionPersistence() (enabled bool, former int)
	// SetPairingSink installs the node's pairing recorder: the bridge
	// hands it the commissionee side's signals (internal/pairsignal);
	// nil removes it.
	SetPairingSink(sink pairsignal.Sink)
	// ReopenOwnWindow is the attached commissioning window's
	// OpenOwnWindow for the default time that leaves a PASE lockout in
	// force: the node brings its window back after too many failed
	// attempts closed another one.
	ReopenOwnWindow(ctx context.Context) error
	// ReopenAfterLockout opens the node's own window again that failed
	// attempts closed, the window of generation closed, for the time that one
	// was opened for, and leaves the growth of the PASE lockout as it is. It
	// opens nothing, and is no error, once another window opened or the host
	// closed or revoked the window since.
	ReopenAfterLockout(closed uint64) error
	// PaseLockoutEnd is when the PASE lockout the failed attempts engaged
	// ends, on the bridge's clock; zero for none.
	PaseLockoutEnd() time.Time
	// CommissionableInstance is the instance name of the commissionable
	// record the bridge published, "" for none.
	CommissionableInstance() string
}

// Adapter is the view node's internal tests have of a *bridge.CaseAdapter; a
// host installs a session from the [sigma.Established] value its callback
// receives.
type Adapter interface {
	// StakedSessionID is the session id set aside for the adapter's handshake.
	StakedSessionID() datatype.SessionID
	// SessionParameters are those the adapter's responder states, nil for none.
	SessionParameters() *sessionparams.Parameters
}

// The resolvers. Each is set by bridge's init; nil until that package is
// linked.
var (
	// Of returns the view of b, a non-nil *bridge.Bridge.
	Of func(b any) Bridge
	// AdapterOf returns the view of a, a *bridge.CaseAdapter; a nil
	// adapter holds no responder.
	AdapterOf func(a any) Adapter
)
