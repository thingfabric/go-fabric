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
	// Logger receives the diagnostics; nil discards them.
	Logger *slog.Logger
	// Clock paces the store's flush; nil is the system clock.
	Clock exchange.Clock
	// Rand returns the jitter draw in [0, 1) of the subscription ceiling;
	// nil is math/rand/v2.Float64.
	Rand func() float64

	// owner is the registry that builds the node (Registry.nodeConfig),
	// nil for a node no registry holds.
	owner *Registry
	// observe, a test seam (nil in production), registers observers on
	// the node before it loads its stored image, so a test sees the
	// events of the load (ClientStructure.ts:183-232), which no
	// registration made after New can.
	observe func(*Node)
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
