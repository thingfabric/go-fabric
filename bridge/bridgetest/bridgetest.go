// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package bridgetest provides the affordances a test outside package bridge
// needs to put a [bridge.Bridge] into a chosen state without sending
// anything over the wire — and, in [Commissioner], the controller a test
// needs to reach that state over the wire instead: a commissioner that
// commissions a device onto a fabric of its own and then reads, writes,
// invokes and subscribes over CASE.
//
// It exists for the same reason net/http/httptest does: the production API
// is shaped for the daemon that runs the bridge, and a test driving it from
// outside needs a few things the daemon never asks for. Adding those to
// bridge.Bridge would make every consumer see — and eventually depend on —
// entry points that exist only to serve tests, so they live here instead and
// reach the bridge through a module-internal seam.
//
// For a device built with node.New,
// [thingfabric.dev/go-fabric/fabrictest] runs the device and the
// module's controller in process on an in-memory network and a fake
// clock, commissioned with a Site's CommissionedPair. Commissioner stays
// the controller for a bridge a host builds itself (bridge.New) and for a
// test on loopback UDP and the wall clock.
//
// The scaffolding a test also needs to CONSTRUCT a bridge — the in-memory
// endpoint store and the empty-fleet snapshotter — lives one level down in
// [thingfabric.dev/go-fabric/endpoint/endpointtest], because it refers to
// no bridge and so stays importable from the bridge's own white-box tests.
package bridgetest

import (
	"errors"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/internal/bridgeseam"
)

// Errors reported by this package.
var (
	// ErrNoBridge is returned when the bridge argument is nil.
	ErrNoBridge = errors.New("bridgetest: nil bridge")
)

// AckPumpTick runs one iteration of the bridge's ACK-pump tick at time now
// and reports how many StandaloneAck datagrams it emitted.
//
// This is the whole tick: the due StandaloneAcks, the outbound-reliable
// retransmits, and the timed-deadline sweep. bridge.Bridge.RunAckPumpOnce
// covers only the first of the three, so a test that needs a retransmit to
// fire deterministically had to start the real pump goroutine and wait for
// its 50 ms ticker instead.
//
// It runs the same code the pump goroutine runs, and resolves the trackers
// per call rather than once at pump start, so a tracker attached after
// bridge.Bridge.Start is driven too.
func AckPumpTick(b *bridge.Bridge, now time.Time) (int, error) {
	if b == nil {
		return 0, ErrNoBridge
	}
	emitted, ok := bridgeseam.AckPumpTick(b, now)
	if !ok {
		return 0, ErrNoBridge
	}
	return emitted, nil
}

// SubscriptionPersistence reports whether b keeps its subscriptions for the
// next run (bridge.Bridge.SetSubscriptionPersistence) and how many
// subscriptions of the previous run wait for
// bridge.Bridge.ReestablishFormerSubscriptions.
func SubscriptionPersistence(b *bridge.Bridge) (enabled bool, former int, err error) {
	if b == nil {
		return false, 0, ErrNoBridge
	}
	enabled, former, ok := bridgeseam.SubscriptionPersistence(b)
	if !ok {
		return false, 0, ErrNoBridge
	}
	return enabled, former, nil
}
