// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package interactionseam carries the one-way seams into client/interaction
// that are not public API, which client/interaction installs from its init. It
// must not import that package, so each hook is held as any and has its type in
// its comment; a user asserts it once, at its own initialisation.
//
// Two are for tests only: through them the tests of the controller look into
// the subscription registry, which shows a host only what a host needs.
//
// The third is how a client node (controller/client) takes part in the
// subscription it sustains: the node reads the peer once before the first
// subscription, and knows whether the peer sleeps. Those are the node's
// affairs, which it would overwrite in a request of its host's, so they are no
// fields of interaction.SustainOptions.
package interactionseam

import (
	"context"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
)

// PeerSubscription is func(*interaction.Subscriptions,
// exchange.PeerAddress, uint32) *interaction.Subscription: the peer
// subscription registered by peer and id, nil for none.
var PeerSubscription any

// Blocked is func(*interaction.Subscriptions) bool: whether the registry
// takes no new report.
var Blocked any

// SustainForNode is func(*interaction.SustainOptions, SustainNode): it gives
// the options the node's part.
var SustainForNode any

// SustainNode is what a client node takes part with in a subscription it
// sustains. Each may be nil.
type SustainNode struct {
	// BootstrapRead runs before an attempt until it succeeds — the hook of
	// bootstrapWithRead (SustainedSubscription.ts:209-223 at effbe2151); an
	// error fails the attempt. The request is refreshed after it.
	BootstrapRead func(ctx context.Context) error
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
