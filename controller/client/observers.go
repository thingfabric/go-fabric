// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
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
// delayed events — ClientStructure.ts:375-379). A panic in an observer is
// logged (matter.controller.client.hook_failed) and the others run
// (ClientStructureEvents.ts:138-144).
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

// signal adapts an observer without a value; nil stays nil, so it
// registers nothing.
func signal(fn func()) func(struct{}) {
	if fn == nil {
		return nil
	}
	return func(struct{}) { fn() }
}

// clusterChange is the value of a cluster event.
type clusterChange struct {
	ep *Endpoint
	c  *Cluster
}

// nodeValue is an event's value with the node it is about, as the
// registry's observers receive it.
type nodeValue[T any] struct {
	n *Node
	v T
}

// nodeObservers are a node's own observers, one list per event.
type nodeObservers struct {
	endpointInstalled, configurationVersionChanged    observe.Listeners[*Endpoint]
	clusterInstalled, clusterReplaced, clusterDeleted observe.Listeners[clusterChange]
	connectionStateChanged                            observe.Listeners[ConnectionState]
	subscriptionStatusChanged                         observe.Listeners[bool]
	event                                             observe.Listeners[RecordedEvent]
	changed, subscriptionAlive, seeded                observe.Listeners[struct{}]
	commissioned, decommissioned, deleted             observe.Listeners[struct{}]
}

// registryObservers are a registry's observers of every node it holds.
type registryObservers struct {
	endpointInstalled, configurationVersionChanged    observe.Listeners[nodeValue[*Endpoint]]
	clusterInstalled, clusterReplaced, clusterDeleted observe.Listeners[nodeValue[clusterChange]]
	connectionStateChanged                            observe.Listeners[nodeValue[ConnectionState]]
	subscriptionStatusChanged                         observe.Listeners[nodeValue[bool]]
	event                                             observe.Listeners[nodeValue[RecordedEvent]]
	changed, subscriptionAlive, seeded                observe.Listeners[nodeValue[struct{}]]
	commissioned, decommissioned, deleted             observe.Listeners[nodeValue[struct{}]]
}

// noRegistry are the registry observers of a node no registry holds:
// nothing registers on them.
var noRegistry registryObservers

// fire tells the node's own observers of an event, then the registry's.
func fire[T any](n *Node, event string, own *observe.Listeners[T], all *observe.Listeners[nodeValue[T]], v T) {
	own.Emit(n.log, hookFailed, event, v)
	all.Emit(n.log, hookFailed, event, nodeValue[T]{n: n, v: v})
}

// registered adapts a registry observer to the node and the value.
func registered[T any](l *observe.Listeners[nodeValue[T]], fn func(*Node, T)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[T]) { fn(x.n, x.v) })
}

// registeredSignal adapts a registry observer of a value-less event.
func registeredSignal(l *observe.Listeners[nodeValue[struct{}]], fn func(*Node)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[struct{}]) { fn(x.n) })
}

// registeredCluster adapts a registry observer of a cluster event.
func registeredCluster(l *observe.Listeners[nodeValue[clusterChange]], fn func(*Node, *Endpoint, *Cluster)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x nodeValue[clusterChange]) { fn(x.n, x.v.ep, x.v.c) })
}

// ownCluster adapts a node observer of a cluster event.
func ownCluster(l *observe.Listeners[clusterChange], fn func(*Endpoint, *Cluster)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return l.Add(func(x clusterChange) { fn(x.ep, x.c) })
}

// OnEndpointInstalled registers fn for every endpoint that joined the
// image under its owner. Its clusters come with it; no cluster-installed
// event follows for them (ClientStructureEvents.ts:88-107).
func (n *Node) OnEndpointInstalled(fn func(ep *Endpoint)) (stop func()) {
	return n.on.endpointInstalled.Add(fn)
}

// OnClusterInstalled registers fn for every cluster that joined an
// installed endpoint.
func (n *Node) OnClusterInstalled(fn func(ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterInstalled, fn)
}

// OnClusterReplaced registers fn for every installed cluster whose shape
// changed (its revision, features, attribute or command lists).
func (n *Node) OnClusterReplaced(fn func(ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterReplaced, fn)
}

// OnClusterDeleted registers fn for every cluster the peer's ServerList
// dropped.
func (n *Node) OnClusterDeleted(fn func(ep *Endpoint, c *Cluster)) (stop func()) {
	return ownCluster(&n.on.clusterDeleted, fn)
}

// OnChanged registers fn for every applied read or report
// (ClientStructure.ts:166-168, :1550).
func (n *Node) OnChanged(fn func()) (stop func()) { return n.on.changed.Add(signal(fn)) }

// OnConnectionStateChanged registers fn for every change of the
// connection state (ClientNodeLifecycle.ts:101-107), delivered in order.
func (n *Node) OnConnectionStateChanged(fn func(s ConnectionState)) (stop func()) {
	return n.on.connectionStateChanged.Add(fn)
}

// OnSubscriptionStatusChanged registers fn for every time the default
// subscription gained or lost its underlying subscription
// (NetworkClient.ts:226-231 at db91886c).
func (n *Node) OnSubscriptionStatusChanged(fn func(active bool)) (stop func()) {
	return n.on.subscriptionStatusChanged.Add(fn)
}

// OnSubscriptionAlive registers fn for every report or keepalive the
// default subscription delivered, and its establishment
// (NetworkClient.ts:179-200, :233-235 at db91886c). For a report it runs after the
// report's other events — its endpoint, cluster and peer events — as
// matter.js emits subscriptionAlive once the report's mutate has finished.
func (n *Node) OnSubscriptionAlive(fn func()) (stop func()) {
	return n.on.subscriptionAlive.Add(signal(fn))
}

// OnEvent registers fn for every event the peer reported, for every
// cluster: e.Decoded is the payload decoded through the event's
// definition, the raw [spec.Node] when there is none, nil without a
// payload. Only the default subscription while it is current, its
// bootstrap read and the newly-commissioned read deliver here (and raise
// the event cursor); a host's own Read or Subscribe returns its events in
// its Report only (matter.js ClientStructure.ts:412,
// NetworkClient.ts:171-173). The event is in [Node.EventHistory] when fn
// runs, so fn is the history's change notification.
func (n *Node) OnEvent(fn func(e RecordedEvent)) (stop func()) { return n.on.event.Add(fn) }

// OnSeeded registers fn for the moment the structure is known, once —
// BasicInformation is present and every endpoint the root's PartsList
// names is installed, more than the root when no PartsList was reported
// (Peers.ts:760-797, ClientNodeLifecycle.ts:51-75).
func (n *Node) OnSeeded(fn func()) (stop func()) { return n.on.seeded.Add(signal(fn)) }

// OnDecommissioned registers fn for the node's removal from its fabric by
// a [Registry], or the peer's leaving it — matter.js
// lifecycle.decommissioned (node/NodeLifecycle.ts:105-110), emitted when
// the peer address is cleared (CommissioningClient.ts:637-646) and on a
// leave event (node/client/Peers.ts:827). On a leave it runs inside the
// [Registry]'s fabric operation, before the node's sessions go and it is
// deleted (Peers.ts:826-833): fn must not start a fabric operation of the
// same registry (decommission, a fabric change), which waits for that one
// to end.
func (n *Node) OnDecommissioned(fn func()) (stop func()) {
	return n.on.decommissioned.Add(signal(fn))
}

// OnDeleted registers fn for the node's leaving its [Registry] —
// [Registry.Forget], [Registry.Erase], a decommission, a peer's leave, the
// cull of an expired commissionable node, or a
// [Registry.CompleteCommissioning] that failed after the node was created
// — once it closed; the registry no longer holds it. matter.js's Peers
// carries a deleted observable of its own (node/client/Peers.ts:112 at
// db021da0). It can run inside the registry's fabric operation (Erase, a
// leave): fn must not start a fabric operation of the same registry.
func (n *Node) OnDeleted(fn func()) (stop func()) { return n.on.deleted.Add(signal(fn)) }

// OnCommissioned registers fn for the node's commissioning by the
// registry — matter.js lifecycle.commissioned (CommissioningClient.ts:359
// at db021da0), emitted after the record and settings are saved and
// before the node starts.
func (n *Node) OnCommissioned(fn func()) (stop func()) { return n.on.commissioned.Add(signal(fn)) }

// OnConfigurationVersionChanged registers fn for every report that changed
// the ConfigurationVersion of the node's BasicInformation (ep the root) or
// of a bridged endpoint's BridgedDeviceBasicInformation — matter.js
// lifecycle.configurationVersionChanged (node/client/Peers.ts:757,
// :803-814). The first value the image takes is no change.
func (n *Node) OnConfigurationVersionChanged(fn func(ep *Endpoint)) (stop func()) {
	return n.on.configurationVersionChanged.Add(fn)
}

// The registry-wide registrations: each is the node registration of the
// same name for every node the registry holds, now and later, with the
// node first — what a host composes per node id (matter.js gives each
// paired node its own events, packages/matter.js/src/device/PairedNode.ts:277-290
// at db021da0). A node's own observers run before these.

// OnNodeEndpointInstalled is [Node.OnEndpointInstalled] for every node.
func (r *Registry) OnNodeEndpointInstalled(fn func(n *Node, ep *Endpoint)) (stop func()) {
	return registered(&r.on.endpointInstalled, fn)
}

// OnNodeClusterInstalled is [Node.OnClusterInstalled] for every node.
func (r *Registry) OnNodeClusterInstalled(fn func(n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterInstalled, fn)
}

// OnNodeClusterReplaced is [Node.OnClusterReplaced] for every node.
func (r *Registry) OnNodeClusterReplaced(fn func(n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterReplaced, fn)
}

// OnNodeClusterDeleted is [Node.OnClusterDeleted] for every node.
func (r *Registry) OnNodeClusterDeleted(fn func(n *Node, ep *Endpoint, c *Cluster)) (stop func()) {
	return registeredCluster(&r.on.clusterDeleted, fn)
}

// OnNodeChanged is [Node.OnChanged] for every node.
func (r *Registry) OnNodeChanged(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.changed, fn)
}

// OnNodeConnectionStateChanged is [Node.OnConnectionStateChanged] for
// every node.
func (r *Registry) OnNodeConnectionStateChanged(fn func(n *Node, s ConnectionState)) (stop func()) {
	return registered(&r.on.connectionStateChanged, fn)
}

// OnNodeSubscriptionStatusChanged is [Node.OnSubscriptionStatusChanged]
// for every node.
func (r *Registry) OnNodeSubscriptionStatusChanged(fn func(n *Node, active bool)) (stop func()) {
	return registered(&r.on.subscriptionStatusChanged, fn)
}

// OnNodeSubscriptionAlive is [Node.OnSubscriptionAlive] for every node.
func (r *Registry) OnNodeSubscriptionAlive(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.subscriptionAlive, fn)
}

// OnNodeEvent is [Node.OnEvent] for every node.
func (r *Registry) OnNodeEvent(fn func(n *Node, e RecordedEvent)) (stop func()) {
	return registered(&r.on.event, fn)
}

// OnNodeSeeded is [Node.OnSeeded] for every node.
func (r *Registry) OnNodeSeeded(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.seeded, fn)
}

// OnNodeDecommissioned is [Node.OnDecommissioned] for every node.
func (r *Registry) OnNodeDecommissioned(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.decommissioned, fn)
}

// OnNodeDeleted is [Node.OnDeleted] for every node, a node that failed to
// load included.
func (r *Registry) OnNodeDeleted(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.deleted, fn)
}

// OnNodeCommissioned is [Node.OnCommissioned] for every node.
func (r *Registry) OnNodeCommissioned(fn func(n *Node)) (stop func()) {
	return registeredSignal(&r.on.commissioned, fn)
}

// OnNodeConfigurationVersionChanged is [Node.OnConfigurationVersionChanged]
// for every node.
func (r *Registry) OnNodeConfigurationVersionChanged(fn func(n *Node, ep *Endpoint)) (stop func()) {
	return registered(&r.on.configurationVersionChanged, fn)
}
