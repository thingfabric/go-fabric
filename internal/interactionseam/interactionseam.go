// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package interactionseam carries the one-way seams into client/interaction
// that are not public API.
//
// Two are for tests only: through them the tests of the controller look into
// the subscription registry, which shows a host only what a host needs.
// client/interaction installs them from its init; the package must not import
// client/interaction, so each is held as any and has its type in its comment.
//
// The third is how a client node (controller/client) takes part in the
// subscription it sustains ([SustainNode]): the node reads the peer once before
// the first subscription, renews the data versions its image has, and knows
// whether the peer sleeps. Those are the node's affairs, which it would
// overwrite in a request of its host's, so they are no fields of
// interaction.SustainOptions. They go along with the context of the Subscribe.
package interactionseam

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
)

// PeerSubscription is func(*interaction.Subscriptions,
// exchange.PeerAddress, uint32) *interaction.Subscription: the peer
// subscription registered by peer and id, nil for none.
var PeerSubscription any

// Blocked is func(*interaction.Subscriptions) bool: whether the registry
// takes no new report.
var Blocked any

// WithNode is ctx for the Subscribe of a client node, which makes a sustained
// subscription with the node's part in it.
func WithNode(ctx context.Context, node SustainNode) context.Context {
	return context.WithValue(ctx, nodeKey{}, node)
}

// NodeOf is the node's part ctx carries, the zero one for any other caller.
func NodeOf(ctx context.Context) SustainNode {
	node, _ := ctx.Value(nodeKey{}).(SustainNode)
	return node
}

type nodeKey struct{}

// Selection is what a subscribe request asks for: its paths and its filters.
type Selection struct {
	Attributes         []im.ConcreteAttributePath
	Events             []im.ConcreteEventPath
	DataVersionFilters []im.DataVersionFilter
	EventFilters       []im.EventMinimumNumber
	NoFabricFilter     bool
}

// SustainNode is what a client node takes part with in a subscription it
// sustains. Each may be nil.
type SustainNode struct {
	// BootstrapRead runs before an attempt until it succeeds — the hook of
	// bootstrapWithRead (SustainedSubscription.ts:209-223 at effbe2151); an
	// error fails the attempt. The request is refreshed after it.
	BootstrapRead func(ctx context.Context) error
	// Refresh rewrites what the request asks for before every attempt but the
	// very first, so that it can send the data versions as they are then —
	// matter.js refreshRequest (subscription/ClientSubscribe.ts:32-39,
	// SustainedSubscription.ts:205-208 at effbe2151).
	Refresh func(Selection) Selection
	// MaxEventNumberChanged is called with the new highest event number
	// once a report raised it, after Updated returned and before the report
	// counts as delivered; an error is logged and the subscription
	// continues — matter.js maxEventNumberChanged
	// (SustainedSubscription.ts:354-364 at effbe2151).
	MaxEventNumberChanged func(ctx context.Context, number datatype.EventNumber) error
	// Wakefulness returns the peer's ICD wakefulness, nil while the peer is
	// no registered ICD — matter.js icdWakefulness
	// (ClientSubscribe.ts:51-56). It is asked again on every iteration, so a
	// peer registered later or flipped SIT⇄LIT is honoured live: while it
	// requires awaiting the subscription parks instead of retrying on a
	// timer, holds the wakefulness while subscribed, and recreates itself on
	// an operating-mode flip (SustainedSubscription.ts:116-337).
	Wakefulness func() *icd.PeerWakefulness
	// PeerFed registers fn for the start of a peer's ICD registration on the
	// fabric, with the peer's node id — matter.js peerFed
	// (SustainedSubscription.ts:600-605, FabricIcd peerFed); it returns the
	// unsubscribe. Only a subscription whose peer has no wakefulness uses it:
	// on the peer's registration it is made anew, for the operating mode the
	// registration states.
	PeerFed func(fn func(peerNodeID datatype.NodeID)) (unsubscribe func())
}
