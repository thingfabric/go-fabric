// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fabrictestseam carries the one-way seams into a fabrictest site
// that are not public API: the client machinery a site's controller runs
// on, the layers below a site's device, and a pair's transport. The
// module's own tests drive those layers; a host's test drives the facade —
// fabrictest's wire helpers, a pair's client node, a device's node —
// and reaches none of this (review 2026-11 W5-ex-12, owner decision
// 2026-11-02).
//
// Direction of the edge: package fabrictest installs the resolvers from its
// init; the module's tests call them with fabrictest's own values.
//
// Form R (one resolver per subject type): fabrictest imports this package
// to install the resolvers, so a resolver takes its subject as any — a
// *fabrictest.Device, *fabrictest.Controller or *fabrictest.Pair —
// asserts it once and returns a view typed over the lower packages below.
// A resolver called with any other value panics.
package fabrictestseam

import (
	"context"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/mdns"
)

// Device is the view of a *fabrictest.Device.
type Device interface {
	// Advertiser is the device's DNS-SD advertiser — the records the site
	// answers queries with.
	Advertiser() mdns.Advertiser
	// Endpoints are the endpoints the device's node serves: the root, the
	// Aggregator and the bridged ones.
	Endpoints() []*endpoint.Endpoint
}

// Controller is the view of a *fabrictest.Controller.
type Controller interface {
	// Exchanges is the controller's exchange manager.
	Exchanges() *exchange.Manager
	// Names is the controller's DNS-SD cache, answered by the site.
	Names() *discovery.Names
	// Peers is the controller's peer set.
	Peers() *peer.Set
	// Resumption is the peer set's CASE resumption store, on the
	// controller's database.
	Resumption() handshake.ResumptionStore
	// Subscriptions is the controller's subscription registry.
	Subscriptions() *interaction.Subscriptions
}

// Pair is the view of a *fabrictest.Pair.
type Pair interface {
	// Peer is the controller's peer of the pair's device, holding the
	// CASE session; nil before commissioning.
	Peer() *peer.Peer
	// Interaction is the controller's interaction with the device over
	// Peer; nil before commissioning. A pair of Controller.PASE speaks
	// over PASESession instead.
	Interaction() *interaction.Interaction
	// PASESession is the PASE session of a pair of Controller.PASE; nil
	// otherwise.
	PASESession() *exchange.Session
	// Connect returns the controller's interaction with the pair's
	// device, opening a CASE session first when the peer holds none —
	// node-helpers.ts interaction.connect (:374).
	Connect(ctx context.Context) (*interaction.Interaction, error)
	// Exchange sends one Interaction Model message on a new exchange over
	// the pair's session and returns the device's first answer: the raw
	// request the controller's own formulation refuses to send
	// (AttributeWriteResponseTest.ts writeAttrRaw).
	Exchange(ctx context.Context, opcode uint8, payload []byte) (*exchange.Message, error)
}

// The resolvers. Each is set by fabrictest's init; nil until that package
// is linked.
var (
	// DeviceOf returns the view of d, a *fabrictest.Device.
	DeviceOf func(d any) Device
	// ControllerOf returns the view of c, a *fabrictest.Controller.
	ControllerOf func(c any) Controller
	// PairOf returns the view of p, a *fabrictest.Pair.
	PairOf func(p any) Pair
)
