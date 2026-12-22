// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"errors"
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
)

// Config is what every node of a [Registry] is built with
// ([RegistryConfig].Node): a node exists only as a registry's, which
// gives it its id, its store, its peer and interaction once it is
// commissioned, its image quota and its ICD client; the commissioning
// choices are a commission's ([CommissionOptions]).
type Config struct {
	// FlushInterval batches store writes (storage/client/ClientCacheBuffer.ts:41-48);
	// 0 writes through.
	FlushInterval time.Duration
	// EventHistory is the number of events the node keeps for
	// [Node.EventHistory], the oldest dropped first: 0 keeps
	// [DefaultEventHistory], a negative value none.
	EventHistory int
	// Logger receives the diagnostics; nil is the registry's logger.
	Logger *slog.Logger
	// Clock paces the store's flush; nil is the system clock.
	Clock clock.Clock
	// Rand returns the jitter draw in [0, 1) of the subscription ceiling;
	// nil is math/rand/v2.Float64.
	Rand func() float64
}

// nodeSpec is what one node is built from: the registry's template and
// what the registry sets per node ([Registry.nodeSpec]).
type nodeSpec struct {
	Config
	// ID is the node's local id, the store key ("peer1"; the registry
	// allocates them).
	ID string
	// Peer is the remote node: its address, sessions and connection
	// process. Nil leaves the connection state to the subscription alone
	// (NetworkClient.ts:223, a node without a peer).
	Peer *peer.Peer
	// Interaction is the interaction bound to Peer, nil while the node is
	// not commissioned.
	Interaction *interaction.Interaction
	// Store persists the image; nil is a [MemoryStore] of this node's own.
	Store Store
	// AutoSubscribe, DefaultSubscription, NewlyCommissioned and
	// NoInitialRead are the commissioning choices: only a test sets them
	// at the build — the registry builds every node without them, and a
	// commission applies its [CommissionOptions] to the built node.
	// AutoSubscribe true and a DefaultSubscription replace the stored
	// settings.
	AutoSubscribe       bool
	DefaultSubscription *SubscribeOptions
	NewlyCommissioned   bool
	NoInitialRead       bool

	// owner is the registry that builds the node, nil only for a node a
	// test builds on its own.
	owner *Registry
	// observe, a test seam (nil in production), registers observers on
	// the node before it loads its stored image, so a test sees the
	// events of the load (ClientStructure.ts:183-232), which no
	// registration made after the build can.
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
	// at [Node.SetDefaultSubscription] (ClientStructure.ts:357-404,
	// :587-590 at effbe2151).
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
	// ErrConfig: an invalid RegistryConfig or request.
	ErrConfig = errors.New("client: invalid config")
	// ErrLoadFailed: a stored node that failed to load — [Node.LoadError]
	// and its Start; the registry keeps it so its id stays visible
	// (Peers.ts:150-167 at effbe2151).
	ErrLoadFailed = errors.New("client: node is unavailable because it failed to load")
	// ErrNotPersisted: a change of the node's record or settings took
	// effect, but saving it failed; the error wraps the store's. The node
	// works on with the change, and a restart loads what was saved before.
	ErrNotPersisted = errors.New("client: node state was changed but not saved")
)
