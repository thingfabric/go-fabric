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

	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/sigma"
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
	// OnWindowTransition registers fn on the attached commissioning
	// window's transitions, with the bridge.WindowState each transition
	// left, taken where it changed; a no-op stop when no window is
	// attached.
	OnWindowTransition(fn func(state any)) (stop func())
	// OpenOwnWindow is the attached commissioning window's OpenOwnWindow
	// that hands opened the generation of the window it opens, under the
	// window's lock where it opens: opened stores it and returns. A window
	// is attached (the node facade attaches one at construction).
	OpenOwnWindow(ctx context.Context, timeout time.Duration, opened func(generation uint64)) error
	// ReopenOwnWindow is the attached commissioning window's
	// OpenOwnWindow for the default time that leaves a PASE lockout in
	// force: the node brings its window back after too many failed
	// attempts closed another one.
	ReopenOwnWindow(ctx context.Context) error
	// SetVerifierInstaller is the attached commissioning window's
	// SetPaseVerifierInstaller with an installer that is told the
	// generation of the window a verifier is for, nil for none. A window
	// is attached.
	SetVerifierInstaller(install func(generation uint64, verifier []byte, iterations uint32, salt []byte) (restore func(), err error))
	// CommissionableInstance is the instance name of the commissionable
	// record the bridge published, "" for none.
	CommissionableInstance() string
}

// Adapter is the test-support view of a *bridge.CaseAdapter.
type Adapter interface {
	// Responder returns the responder the adapter wraps as it stands when
	// read, nil when it holds none. Test support for node's internal
	// tests, which read the session id a handshake staked and the
	// parameters the responder announces; a host installs a session from
	// the [sigma.Established] value its callback receives instead.
	Responder() *sigma.Responder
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
