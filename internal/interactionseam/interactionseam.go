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
// the first subscription, and knows whether the peer sleeps. Those are the node's affairs, which it would
// overwrite in a request of its host's, so they are no fields of
// interaction.SustainOptions. They go along with the context of the Subscribe.
//
// The fourth tells a client node whether an invoke it makes reached the wire
// ([WithInvokeSent]).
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

// WithInvokeSent is ctx for one Invoke, which calls sent once its
// InvokeRequest went out for the first time, before it waits for anything of
// the peer. An Invoke that fails without that call sent the peer no command:
// its error alone does not say so, as the end of its context is the same
// error while a session is being established and while the answer is awaited.
func WithInvokeSent(ctx context.Context, sent func()) context.Context {
	return context.WithValue(ctx, invokeSentKey{}, sent)
}

// InvokeSentOf is the sent of [WithInvokeSent], nil for any other caller.
func InvokeSentOf(ctx context.Context) func() {
	sent, _ := ctx.Value(invokeSentKey{}).(func())
	return sent
}

type invokeSentKey struct{}

// ModuleRequestKey marks the key for hostcall.Enter: an invoke a host makes
// from a call into it is not the one sent waits for.
func (invokeSentKey) ModuleRequestKey() {}

type nodeKey struct{}

// ModuleRequestKey marks the key for hostcall.Enter: a call into the host does not
// carry the node's part.
func (nodeKey) ModuleRequestKey() {}

// SustainNode is what a client node takes part with in a subscription it
// sustains. Each may be nil.
type SustainNode struct {
	// BootstrapRead runs before an attempt until it succeeds — the hook of
	// bootstrapWithRead (SustainedSubscription.ts:209-223 at 2fc8945be); an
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
