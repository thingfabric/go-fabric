// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"

	"thingfabric.dev/go-fabric/internal/observe"
)

// A node's events are observed with the On… registrations of the [Node]
// for that node and of the [Registry] for every node it holds (ADR 0025
// principle 8, the same rule as the node facade's observers). Each
// registration returns the function that removes it, which may be called
// more than once; it sees the events from the moment it is made — the
// image a node restores from the store is in place when the registry is
// returned, and no event announces it. A node's own observers run first,
// then the registry's, each in registration order, after the node's lock
// is released and in the order the structure produced the events (the
// events delivered at once, the structure events, Changed, then the
// delayed events — ClientStructure.ts:503-512). A panic in an observer is
// logged (matter.controller.client.hook_failed) and the others run
// (ClientStructureEvents.ts:155-161).
//
// The observers of a subscription report run on the node's ordered job
// queue, after the report's StatusResponse (ClientStructure.ts:417-439):
// one may block without holding the peer's exchange, but it must not call
// Node.Stop or Node.Close, which drain that queue, nor Node.Start on a
// stopped node or Node.SetDefaultSubscription, which wait for it before
// the cache adopts a fabric filter — all within their context: an
// observer still blocked when it ends makes them return its error. The
// observers of a read's result run on the caller's goroutine before the
// read returns when no report's observers are pending; with some pending
// they take their place behind them on the queue, and the read returns
// before they run.

// hookFailed is the log message of a panicking observer.
const hookFailed = "matter.controller.client.hook_failed"

// Every observer gets ctx first: the context the event arose under, without
// its cancellation, so an observer may carry the host's values on but is
// never cut off by an operation that ended. An event of a report — a
// subscription's or a read's — or of the node's own lifecycle (its
// connection state, its seeding, a peer's leave) gets the registry's
// handler base ([interaction.Subscriptions.BaseContext], the controller's
// [thingfabric.dev/go-fabric/controller.Config].HandlerContext values); an
// event a host operation caused — a commissioning, a decommission, a
// Forget, a read the host made — gets that operation's context without its
// cancellation.

// event is an event's value with the context it is delivered under.
type event[T any] struct {
	ctx context.Context
	v   T
}

// clusterChange is the value of a cluster event.
type clusterChange struct {
	ep *Endpoint
	c  *Cluster
}

// nodeValue is an event's value with the node it is about and its
// context, as the registry's observers receive it.
type nodeValue[T any] struct {
	ctx context.Context
	n   *Node
	v   T
}

// nodeObservers are a node's own observers, one list per event.
type nodeObservers struct {
	endpointInstalled, configurationVersionChanged    observe.Listeners[event[*Endpoint]]
	clusterInstalled, clusterReplaced, clusterDeleted observe.Listeners[event[clusterChange]]
	connectionStateChanged                            observe.Listeners[event[ConnectionState]]
	subscriptionStatusChanged                         observe.Listeners[event[bool]]
	event                                             observe.Listeners[event[RecordedEvent]]
	changed, subscriptionAlive, seeded                observe.Listeners[event[struct{}]]
	commissioned, decommissioned, deleted, unfinished observe.Listeners[event[struct{}]]
}

// registryObservers are a registry's observers of every node it holds.
type registryObservers struct {
	endpointInstalled, configurationVersionChanged    observe.Listeners[nodeValue[*Endpoint]]
	clusterInstalled, clusterReplaced, clusterDeleted observe.Listeners[nodeValue[clusterChange]]
	connectionStateChanged                            observe.Listeners[nodeValue[ConnectionState]]
	subscriptionStatusChanged                         observe.Listeners[nodeValue[bool]]
	event                                             observe.Listeners[nodeValue[RecordedEvent]]
	changed, subscriptionAlive, seeded                observe.Listeners[nodeValue[struct{}]]
	commissioned, decommissioned, deleted, unfinished observe.Listeners[nodeValue[struct{}]]
}

// noRegistry are the registry observers of a node no registry holds:
// nothing registers on them.
var noRegistry registryObservers

// fire tells the node's own observers of an event, then the registry's,
// under ctx without its cancellation; a nil ctx is the background one, as
// the cluster side's notify seams treat it.
//
//nolint:contextcheck // a nil ctx is the background one; any other is inherited, its cancellation stripped
func fire[T any](ctx context.Context, n *Node, name string, own *observe.Listeners[event[T]], all *observe.Listeners[nodeValue[T]], v T) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithoutCancel(ctx)
	own.Emit(n.log, hookFailed, name, event[T]{ctx: ctx, v: v})
	all.Emit(n.log, hookFailed, name, nodeValue[T]{ctx: ctx, n: n, v: v})
}

// own adapts a node observer to the value.
func own[T any](l *observe.Listeners[event[T]], fn func(context.Context, T)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x event[T]) { fn(x.ctx, x.v) })
}

// ownSignal adapts a node observer of a value-less event.
func ownSignal(l *observe.Listeners[event[struct{}]], fn func(context.Context)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x event[struct{}]) { fn(x.ctx) })
}

// registered adapts a registry observer to the node and the value.
func registered[T any](l *observe.Listeners[nodeValue[T]], fn func(context.Context, *Node, T)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[T]) { fn(x.ctx, x.n, x.v) })
}

// registeredSignal adapts a registry observer of a value-less event.
func registeredSignal(l *observe.Listeners[nodeValue[struct{}]], fn func(context.Context, *Node)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[struct{}]) { fn(x.ctx, x.n) })
}

// registeredCluster adapts a registry observer of a cluster event.
func registeredCluster(l *observe.Listeners[nodeValue[clusterChange]], fn func(context.Context, *Node, *Endpoint, *Cluster)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[clusterChange]) { fn(x.ctx, x.n, x.v.ep, x.v.c) })
}

// ownCluster adapts a node observer of a cluster event.
func ownCluster(l *observe.Listeners[event[clusterChange]], fn func(context.Context, *Endpoint, *Cluster)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x event[clusterChange]) { fn(x.ctx, x.v.ep, x.v.c) })
}

// OnEndpointInstalled registers fn for every endpoint that joined the
// image under its owner. Its clusters come with it; no cluster-installed
// event follows for them (ClientStructureEvents.ts:101-120).
func (n *Node) OnEndpointInstalled(fn func(ctx context.Context, ep *Endpoint)) (stop func()) {
	return own(&n.on.endpointInstalled, fn)
}

// OnClusterInstalled registers fn for every cluster that joined an
// installed endpoint.
func (n *Node) OnClusterInstalled(fn func(ctx context.Context, ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterInstalled, fn)
}

// OnClusterReplaced registers fn for every installed cluster whose shape
// changed (its revision, features, attribute or command lists).
func (n *Node) OnClusterReplaced(fn func(ctx context.Context, ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterReplaced, fn)
}

// OnClusterDeleted registers fn for every cluster the peer's ServerList
// dropped.
func (n *Node) OnClusterDeleted(fn func(ctx context.Context, ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterDeleted, fn)
}

// OnChanged registers fn for every applied read or report
// (ClientStructure.ts:168, :1828-1831).
func (n *Node) OnChanged(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.changed, fn)
}

// OnConnectionStateChanged registers fn for every change of the
// connection state (ClientNodeLifecycle.ts:101-107), delivered in order.
func (n *Node) OnConnectionStateChanged(fn func(ctx context.Context, s ConnectionState)) (stop func()) {
	return own(&n.on.connectionStateChanged, fn)
}

// OnSubscriptionStatusChanged registers fn for every time the default
// subscription gained or lost its underlying subscription
// (NetworkClient.ts:226-231 at 2fc8945be). [Node.Stop] waits for the
// announcements, so fn must not stop, close, forget or erase its node: that
// would wait for fn until its context ends.
func (n *Node) OnSubscriptionStatusChanged(fn func(ctx context.Context, active bool)) (stop func()) {
	return own(&n.on.subscriptionStatusChanged, fn)
}

// OnSubscriptionAlive registers fn for every report or keepalive the
// default subscription delivered, and its establishment
// (NetworkClient.ts:179-200, :233-235 at 2fc8945be). For a report it runs after the
// report's other events — its endpoint, cluster and peer events — as
// matter.js emits subscriptionAlive once the report's mutate has finished.
func (n *Node) OnSubscriptionAlive(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.subscriptionAlive, fn)
}

// OnEvent registers fn for every event the peer reported, for every
// cluster: e.Decoded is the payload decoded through the event's
// definition, the raw [spec.Node] when there is none, nil without a
// payload. Only the default subscription while it is current, its
// bootstrap read and the newly-commissioned read deliver here (and raise
// the event cursor); a host's own Read or Subscribe returns its events in
// its Report only (matter.js ClientStructure.ts:409-411, :426,
// NetworkClient.ts:171-173). The event is in [Node.EventHistory] when fn
// runs, so fn is the history's change notification.
func (n *Node) OnEvent(fn func(ctx context.Context, e RecordedEvent)) (stop func()) {
	return own(&n.on.event, fn)
}

// OnSeeded registers fn for the moment the structure is known, once: the
// root's BasicInformation and every part it lists are in the image; without a
// list, a second endpoint is (Peers.ts:784-816 at 2fc8945be).
func (n *Node) OnSeeded(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.seeded, fn)
}

// OnDecommissioned registers fn for the node's removal from its fabric by
// a [Registry], or the peer's leaving it — matter.js
// lifecycle.decommissioned (node/NodeLifecycle.ts:105-110), emitted when
// the peer address is cleared (CommissioningClient.ts:762-771) and on a
// leave event (node/client/Peers.ts:884 at 2fc8945be). It runs before the
// node is deleted (Peers.ts:883-890), with no lock of the registry held: fn may
// call the registry. The node itself is on its way out: a fabric operation
// on it is refused, and [Registry.ForDevice] creates a new node for its
// device. Only [Registry.Close] can wait for the reaction fn runs in,
// until its context ends.
func (n *Node) OnDecommissioned(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.decommissioned, fn)
}

// OnDeleted registers fn for the node's leaving its [Registry] —
// [Registry.Forget], [Registry.Erase], a decommission, a peer's leave, the
// cull of an expired commissionable node, or a
// [Registry.CompleteCommissioning] that failed after the node was created
// — once it closed; the registry no longer holds it. matter.js's Peers
// carries a deleted observable of its own (node/client/Peers.ts:118 at
// 2fc8945be). It runs after the operation that deleted the node ended, so
// fn may call the registry; only [Registry.Close] can wait for the
// reaction fn runs in, until its context ends.
func (n *Node) OnDeleted(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.deleted, fn)
}

// OnCommissioned registers fn for the node's commissioning by the
// registry — matter.js lifecycle.commissioned (CommissioningClient.ts:373
// at 2fc8945be), emitted after the record and settings are saved and
// before the node starts.
func (n *Node) OnCommissioned(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.commissioned, fn)
}

// OnCommissioningUnfinished registers fn for a [Registry.Commission] or a
// [Registry.CompleteCommissioning] of the node that ended without the device's
// answer to CommissioningComplete ([*commissioner.UnconfirmedError]), also
// because the registry was closed: the node is one with
// [Node.CommissioningUnfinished] from then on. It runs once the operation ended
// and before the call returns, so the node is among
// [Registry.UnfinishedCommissionings] and fn may call the registry. A node that
// was unfinished before, one the registry loaded or one whose
// [Registry.ResumeCommissioning] failed, is not reported.
func (n *Node) OnCommissioningUnfinished(fn func(ctx context.Context)) (stop func()) {
	return ownSignal(&n.on.unfinished, fn)
}

// OnConfigurationVersionChanged registers fn for every report that changed
// the ConfigurationVersion of the node's BasicInformation (ep the root) or
// of a bridged endpoint's BridgedDeviceBasicInformation — matter.js
// lifecycle.configurationVersionChanged (node/client/Peers.ts:775,
// :822-832). The first value the image takes is no change.
func (n *Node) OnConfigurationVersionChanged(fn func(ctx context.Context, ep *Endpoint)) (stop func()) {
	return own(&n.on.configurationVersionChanged, fn)
}

// The registry-wide registrations: each is the node registration of the
// same name for every node the registry holds, ctx first and the node
// second, now and later, with the
// node first — what a host composes per node id (matter.js gives each
// paired node its own events, packages/matter.js/src/device/PairedNode.ts:279-292
// at 2fc8945be). A node's own observers run before these.

// OnNodeEndpointInstalled is [Node.OnEndpointInstalled] for every node.
func (r *Registry) OnNodeEndpointInstalled(fn func(ctx context.Context, n *Node, ep *Endpoint)) (stop func()) {
	return registered(&r.on.endpointInstalled, fn)
}

// OnNodeClusterInstalled is [Node.OnClusterInstalled] for every node.
func (r *Registry) OnNodeClusterInstalled(fn func(ctx context.Context, n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterInstalled, fn)
}

// OnNodeClusterReplaced is [Node.OnClusterReplaced] for every node.
func (r *Registry) OnNodeClusterReplaced(fn func(ctx context.Context, n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterReplaced, fn)
}

// OnNodeClusterDeleted is [Node.OnClusterDeleted] for every node.
func (r *Registry) OnNodeClusterDeleted(fn func(ctx context.Context, n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterDeleted, fn)
}

// OnNodeChanged is [Node.OnChanged] for every node.
func (r *Registry) OnNodeChanged(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.changed, fn)
}

// OnNodeConnectionStateChanged is [Node.OnConnectionStateChanged] for
// every node.
func (r *Registry) OnNodeConnectionStateChanged(fn func(ctx context.Context, n *Node, s ConnectionState)) (stop func()) {
	return registered(&r.on.connectionStateChanged, fn)
}

// OnNodeSubscriptionStatusChanged is [Node.OnSubscriptionStatusChanged]
// for every node.
func (r *Registry) OnNodeSubscriptionStatusChanged(fn func(ctx context.Context, n *Node, active bool)) (stop func()) {
	return registered(&r.on.subscriptionStatusChanged, fn)
}

// OnNodeSubscriptionAlive is [Node.OnSubscriptionAlive] for every node.
func (r *Registry) OnNodeSubscriptionAlive(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.subscriptionAlive, fn)
}

// OnNodeEvent is [Node.OnEvent] for every node.
func (r *Registry) OnNodeEvent(fn func(ctx context.Context, n *Node, e RecordedEvent)) (stop func()) {
	return registered(&r.on.event, fn)
}

// OnNodeSeeded is [Node.OnSeeded] for every node.
func (r *Registry) OnNodeSeeded(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.seeded, fn)
}

// OnNodeDecommissioned is [Node.OnDecommissioned] for every node.
func (r *Registry) OnNodeDecommissioned(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.decommissioned, fn)
}

// OnNodeDeleted is [Node.OnDeleted] for every node, a node that failed to
// load included.
func (r *Registry) OnNodeDeleted(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.deleted, fn)
}

// OnNodeCommissioned is [Node.OnCommissioned] for every node.
func (r *Registry) OnNodeCommissioned(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.commissioned, fn)
}

// OnNodeCommissioningUnfinished is [Node.OnCommissioningUnfinished] for every
// node.
func (r *Registry) OnNodeCommissioningUnfinished(fn func(ctx context.Context, n *Node)) (stop func()) {
	return registeredSignal(&r.on.unfinished, fn)
}

// OnNodeConfigurationVersionChanged is [Node.OnConfigurationVersionChanged]
// for every node.
func (r *Registry) OnNodeConfigurationVersionChanged(fn func(ctx context.Context, n *Node, ep *Endpoint)) (stop func()) {
	return registered(&r.on.configurationVersionChanged, fn)
}
