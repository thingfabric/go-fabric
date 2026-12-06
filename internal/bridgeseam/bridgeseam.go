// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package bridgeseam carries the one-way seams through which packages of
// this module reach bridge internals that are not public API: the
// bridge/bridgetest support package (test support).
//
// Direction of the edge: package bridge installs the hooks below from its
// init; bridgetest reads them. The seam exists because Go has no
// visibility level between "exported to every consumer" and "this package
// only" — and bridgetest is necessarily another package than bridge.
// Without the seam, every affordance bridgetest offers would have to be a
// method on bridge.Bridge, i.e. production API that exists only to serve
// tests.
//
// The seam is module-internal, so it cannot itself become a consumer-visible
// surface: an external module can import bridgetest and nothing else.
package bridgeseam

import (
	"time"

	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport"
)

// The bridge is threaded through as any because this package must not
// import bridge: bridge imports this one to install the hooks, and the
// reverse edge would close an import cycle. Every hook type-asserts back to
// *bridge.Bridge and reports false when handed anything else, so a wrong
// type is a returned error at the bridgetest boundary rather than a panic
// inside it.

// CaseResponder returns the responder a *bridge.CaseAdapter wraps as it
// stands when read, nil when a is no adapter or holds none. Test support
// for node's internal tests, which read the session id a handshake staked
// and the parameters the responder announces; a host installs a session
// from the [sigma.Established] value its callback receives instead.
var CaseResponder func(a any) *sigma.Responder

// AckPumpTick runs one iteration of the bridge's ACK-pump tick — the due
// StandaloneAcks, the outbound-reliable retransmits, and the timed-deadline
// sweep — and reports how many StandaloneAck datagrams it emitted. Unlike
// the long-running pump it resolves the trackers per call, so a caller that
// wires a tracker after Start still drives it.
//
// The second result is false when b is not a bridge.
var AckPumpTick func(b any, now time.Time) (int, bool)

// ServeConn returns the bridge's own receiver of the Matter messages of c
// — a connection of a transport the bridge does not listen on itself, such
// as the BTP peripheral of controller/ble/bletest — the one its BLE
// transport serves each central's session with: deliver hands one
// complete message to the transport-neutral receive path, in delivery
// order, each once its predecessor returned or released its turn, replies
// going back on c; closeConn stops delivering and evicts every session
// bound to c, as a dropped TCP connection does; wait waits for the
// delivered messages' handlers. ok is false when b is not a bridge.
var ServeConn func(b any, c transport.Conn) (deliver func(msg []byte), closeConn, wait func(), ok bool)

// SubscriptionPersistence reads the subscription persistence's state:
// whether it is on (Bridge.SetSubscriptionPersistence) and how many
// subscriptions of the previous run wait for their re-establishment.
// Reports ok false when b is not a bridge.
var SubscriptionPersistence func(b any) (enabled bool, former int, ok bool)
