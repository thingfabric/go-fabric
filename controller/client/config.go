// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"errors"
	"log/slog"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
)

// Config is what every node of a [Registry] is built with
// ([RegistryConfig].Node): a node exists only as a registry's, which
// gives it its id, its store, its peer and interaction once it is
// commissioned, its image quota and its ICD client; the commissioning
// choices are a commission's ([CommissionOptions]).
type Config struct {
	// FlushInterval batches the store writes of reported attribute values
	// (storage/client/ClientCacheBuffer.ts:41-48): the clusters that changed are
	// written once an interval, when the default subscription becomes active
	// and when the node stops. 0 writes each reported change of a
	// cluster at once, with [Store] on a database a commit of its own. A crash
	// loses an interval's values, never their agreement with the stored
	// DataVersion: the node reports them again. The record, the settings and the
	// ICD registration are written at once in any case.
	FlushInterval time.Duration
	// EventHistory is the number of events the node keeps for
	// [Node.EventHistory], the oldest dropped first: 0 keeps
	// [DefaultEventHistory], a negative value none. Large events take the
	// place of several: the history holds 16 KiB for each event it has room
	// for.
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
	// Store persists the image; nil is a [MemoryStore] of this node's own.
	Store Store

	// owner is the registry that builds the node, nil only for a node a
	// test builds on its own.
	owner *Registry
	// maxImageBytes is the node's image quota
	// ([RegistryConfig].MaxImageBytesPerNode); zero or less is
	// [DefaultMaxImageBytesPerNode].
	maxImageBytes int
}

// SubscribeOptions narrows the default subscription — the fields of
// matter.js Subscribe a NetworkClient.State.defaultSubscription overrides
// (NetworkClient.ts:258-272). A nil list keeps the default (every
// attribute, every event urgent); a non-nil one, empty included, replaces
// it.
type SubscribeOptions struct {
	Attributes []AttributePath
	Events     []EventPath
	// NoFabricFilter subscribes unfiltered (fabricFilter false). The cache
	// keeps the values of one fabric view: those of interactions with its
	// recorded filter, which adopts the default subscription's at Start and
	// at [Node.SetDefaultSubscription] (ClientStructure.ts:357-404,
	// :587-590 at 2fc8945be).
	NoFabricFilter bool
	// KeepSubscriptions keeps our other subscriptions with the peer
	// (keepSubscriptions true); the default subscription replaces them.
	KeepSubscriptions bool
	// MinIntervalFloor and MaxIntervalCeiling bound the reporting interval;
	// left, each takes the node's physical default ([Interval],
	// [Node.IntervalBounds]).
	MinIntervalFloor   peer.Setting[time.Duration]
	MaxIntervalCeiling peer.Setting[time.Duration]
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
	// (Peers.ts:150-167 at 2fc8945be).
	ErrLoadFailed = errors.New("client: the node could not be loaded from the store")
	// ErrNotPersisted: a change of the node's record or settings took
	// effect, but saving it failed; the error wraps the store's. The node
	// works on with the change and saves it again by itself: with its next
	// change, after a minute and then after twice as long each time, an hour
	// at most, and when it stops. A restart before one of these succeeds
	// loads what was saved before. A change that was not made, as the store
	// did not take what has to be stored first, is [ErrStoreRefused].
	ErrNotPersisted = errors.New("client: node state was changed but not saved")
	// ErrStoreRefused: nothing was done. Some changes may begin only once the
	// store holds a note of them, so that a restart in their midst finds it, or
	// a counter that must not repeat: a commissioning, a decommission, its
	// take-back, a certificate update. The store did not take that write, or did
	// not answer before the call's context ended, so the change was not made and
	// will not be made later; the error wraps the store's. The node is what it
	// was before the call, one with an unfinished commissioning too, and a
	// device that was being commissioned drops the fabric. Make room and call
	// again. It is never an [ErrNotPersisted], which says the opposite: done,
	// and not saved yet.
	ErrStoreRefused = errors.New("client: nothing was done, the store did not take what has to be stored first")
)
