// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client

import (
	"errors"
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/datatype"
)

// Config configures a [Node].
type Config struct {
	// ID is the node's local id, the store key ("peer1"; the registry of
	// nodes allocates them).
	ID string
	// Peer is the remote node: its address, sessions and connection
	// process. Nil leaves the connection state to the subscription alone
	// (NetworkClient.ts:223, a node without a peer).
	Peer *peer.Peer
	// Interaction is the interaction bound to Peer —
	// commissioner.Commissioner.Interaction(Peer).
	Interaction *interaction.Interaction
	// Store persists the image; nil is a [MemoryStore] of this node's own.
	Store Store
	// FlushInterval batches store writes (storage/client/ClientCacheBuffer.ts:41-48);
	// 0 writes through.
	FlushInterval time.Duration
	// AutoSubscribe starts the default subscription in Start
	// (NetworkClient.ts:432-439; a newly commissioned node sets it,
	// CommissioningClient.ts:308-327). It is persisted: true sets the
	// node's stored setting, false keeps what the store holds.
	AutoSubscribe bool
	// DefaultSubscription narrows the default subscription
	// (NetworkClient.ts:412-421); nil keeps the stored one, which is the
	// wildcard when none was stored.
	DefaultSubscription *SubscribeOptions
	// NewlyCommissioned makes Start read the node once before it subscribes
	// (NetworkClient.ts:137-143, Internal.isNewlyCommissioned); whoever
	// commissioned the node sets it.
	NewlyCommissioned bool
	// NoInitialRead skips that read — autoStateInitialize false
	// (NetworkClient.ts:139, :441-445).
	NoInitialRead bool
	// EventHistory is the number of events the node keeps for
	// [Node.EventHistory], the oldest dropped first: 0 keeps
	// [DefaultEventHistory], a negative value none.
	EventHistory int
	// Hooks are the node's callbacks.
	Hooks Hooks
	// Logger receives the diagnostics; nil discards them.
	Logger *slog.Logger
	// Clock paces the store's flush; nil is the system clock.
	Clock exchange.Clock
	// Rand returns the jitter draw in [0, 1) of the subscription ceiling;
	// nil is math/rand/v2.Float64.
	Rand func() float64

	// maxImageBytes is the node's image quota
	// ([RegistryConfig].MaxImageBytesPerNode); zero or less is
	// [DefaultMaxImageBytesPerNode].
	maxImageBytes int
}

// SubscribeOptions narrows the default subscription — the fields of
// matter.js Subscribe a NetworkClient.State.defaultSubscription overrides
// (NetworkClient.ts:121-128). A nil list keeps the default (every
// attribute, every event urgent); a non-nil one, empty included, replaces
// it.
type SubscribeOptions struct {
	Attributes []AttributePath
	Events     []EventPath
	// NoFabricFilter subscribes unfiltered (fabricFilter false). The cache
	// keeps the values of one fabric view: those of interactions with its
	// recorded filter, which adopts the default subscription's at Start and
	// at [Node.SetDefaultSubscription] (ClientStructure.ts:343-390,
	// :573-576 at db021da0).
	NoFabricFilter bool
	// KeepSubscriptions keeps our other subscriptions with the peer
	// (keepSubscriptions true); the default subscription replaces them.
	KeepSubscriptions bool
	// MinIntervalFloor and MaxIntervalCeiling bound the reporting interval;
	// nil takes the node's physical defaults ([Node.IntervalBounds]).
	MinIntervalFloor   *time.Duration
	MaxIntervalCeiling *time.Duration
}

// Hooks are a node's callbacks. Each is optional; they run after the
// node's lock is released, in the order the structure produced them
// (events delivered at once, the structure events, Changed, then the
// delayed events — ClientStructure.ts:375-379). A panic in a structure
// hook is logged, never raised (ClientStructureEvents.ts:138-144).
//
// The hooks of a subscription report run on the node's ordered job queue,
// after the report's StatusResponse (ClientStructure.ts:417-439): a hook
// may block without holding the peer's exchange, but it must not call
// Node.Stop or Node.Close, which drain that queue, nor Node.Start on a
// stopped node or Node.SetDefaultSubscription, which wait for it before
// the cache adopts a fabric filter — all within their context: a hook
// still blocked when it ends makes them return its error. The hooks of a
// read's result run on the caller's goroutine before the read returns
// when no report's hooks are pending; with some pending they take their
// place behind them on the queue, and the read returns before they run.
type Hooks struct {
	// EndpointInstalled: an endpoint joined the image under its owner. Its
	// clusters come with it; no ClusterInstalled follows for them
	// (ClientStructureEvents.ts:88-107).
	EndpointInstalled func(ep *Endpoint)
	// ClusterInstalled: a cluster joined an installed endpoint.
	ClusterInstalled func(ep *Endpoint, c *Cluster)
	// ClusterReplaced: an installed cluster's shape changed (its revision,
	// features, attribute or command lists).
	ClusterReplaced func(ep *Endpoint, c *Cluster)
	// ClusterDeleted: the peer's ServerList dropped the cluster.
	ClusterDeleted func(ep *Endpoint, c *Cluster)
	// Changed: a read or report was applied (ClientStructure.ts:166-168,
	// :1550).
	Changed func()
	// ConnectionStateChanged: the connection state changed
	// (ClientNodeLifecycle.ts:101-107).
	ConnectionStateChanged func(s ConnectionState)
	// SubscriptionStatusChanged: the default subscription gained or lost
	// its underlying subscription (NetworkClient.ts:181-188).
	SubscriptionStatusChanged func(active bool)
	// SubscriptionAlive: the default subscription delivered a report or a
	// keepalive, or was established (NetworkClient.ts:157-172, :185-187).
	// For a report it runs after the report's other hooks — its
	// EndpointInstalled, cluster and Event hooks — as matter.js emits
	// subscriptionAlive once the report's mutate has finished.
	SubscriptionAlive func()
	// Event: an event the peer reported, for every cluster. value is the
	// payload decoded through the event's definition, the raw [spec.Node]
	// when there is none, nil without a payload. Only the default
	// subscription while it is current, its bootstrap read and the
	// newly-commissioned read deliver here (and raise the event cursor); a
	// host's own Read or Subscribe returns its events in its Report only
	// (matter.js ClientStructure.ts:412, NetworkClient.ts:171-173). The
	// event is in [Node.EventHistory] when the hook runs, so the hook is
	// the history's change notification.
	Event func(endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, e EventData, value any)
	// Seeded: the structure is known, once — BasicInformation is present
	// and every endpoint the root's PartsList names is installed, more than
	// the root when no PartsList was reported (Peers.ts:760-797,
	// ClientNodeLifecycle.ts:51-75).
	Seeded func()
	// Decommissioned: a [Registry] removed the node from its fabric, or the
	// peer left it — matter.js lifecycle.decommissioned
	// (node/NodeLifecycle.ts:105-110), emitted when the peer address is
	// cleared (CommissioningClient.ts:637-646) and on a leave event
	// (node/client/Peers.ts:827). On a leave it runs inside the
	// [Registry]'s fabric operation, before the node's sessions go and it
	// is deleted (Peers.ts:826-833): it must not start a fabric operation
	// of the same registry (decommission, a fabric change), which waits for
	// that one to end.
	Decommissioned func()
	// Deleted: the node left its [Registry] — [Registry.Forget],
	// [Registry.Erase], a decommission, a peer's leave, the cull of an
	// expired commissionable node, or a [Registry.CompleteCommissioning]
	// that failed after the node was created — once it closed; the
	// registry no longer holds it. matter.js's Peers carries a deleted
	// observable of its own (node/client/Peers.ts:112 at db021da0). It can
	// run inside the registry's fabric operation (Erase, a leave): it must
	// not
	// start a fabric operation of the same registry.
	Deleted func()
	// Commissioned: the registry commissioned the node — matter.js
	// lifecycle.commissioned (CommissioningClient.ts:359 at db021da0),
	// emitted after the record and settings are saved and before the node
	// starts.
	Commissioned func()
	// ConfigurationVersionChanged: a report changed the ConfigurationVersion
	// of the node's BasicInformation (ep the root) or of a bridged
	// endpoint's BridgedDeviceBasicInformation — matter.js
	// lifecycle.configurationVersionChanged (node/client/Peers.ts:757,
	// :803-814). The first value the image takes is no change.
	ConfigurationVersionChanged func(ep *Endpoint)
}

// ConnectionState is a node's connection state — matter.js
// NodeConnectionState (ClientNodeLifecycle.ts:16-40), the same values.
type ConnectionState uint8

// Connection states.
const (
	// Connected: the subscription is established and the peer has a
	// session; the data is current.
	Connected ConnectionState = 0
	// Disconnected: disabled, stopped or not started.
	Disconnected ConnectionState = 1
	// Reconnecting: a connection was lost and is being re-established.
	Reconnecting ConnectionState = 2
	// WaitingForDeviceDiscovery: the peer looks offline; the node waits for
	// it to announce itself again.
	WaitingForDeviceDiscovery ConnectionState = 3
)

func (s ConnectionState) String() string {
	switch s {
	case Connected:
		return "Connected"
	case Disconnected:
		return "Disconnected"
	case Reconnecting:
		return "Reconnecting"
	case WaitingForDeviceDiscovery:
		return "WaitingForDeviceDiscovery"
	}
	return "ConnectionState(" + strconv.Itoa(int(s)) + ")"
}

// Errors of a [Node].
var (
	// ErrDisabled: Start of a disabled node — matter.js
	// ClientNetworkRuntime throws (ClientNetworkRuntime.ts:38-43).
	ErrDisabled = errors.New("client: node is disabled")
	// ErrClosed: the node was closed.
	ErrClosed = errors.New("client: node is closed")
	// ErrConfig: an invalid Config.
	ErrConfig = errors.New("client: invalid config")
	// ErrLoadFailed: a stored node that failed to load — [Node.LoadError]
	// and its Start; the registry keeps it so its id stays visible
	// (Peers.ts:144-161 at db021da0).
	ErrLoadFailed = errors.New("client: node is unavailable because it failed to load")
	// ErrNotPersisted: a change of the node's record or settings took
	// effect, but saving it failed; the error wraps the store's. The node
	// works on with the change, and a restart loads what was saved before.
	ErrNotPersisted = errors.New("client: node state was changed but not saved")
)
