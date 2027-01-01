// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package deviceseam carries the one-way seam through which a node binds
// the devices its Aggregator holds: the lifecycle of device.Device
// (endpoint number, reachable, rename, the device's queue and clock)
// reaches the node without a second exported way to add a device.
//
// Direction of the edge: package device installs [Attach], [AheadRows] and
// [OwnSpec] from its init; package node calls Attach from
// Aggregator.Add and Replace, and the detach it returns from Remove,
// Replace and Node.Stop, and AheadRows from node.AheadRows.
package deviceseam

import (
	"context"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/serialqueue"
)

// Host is what a node gives a device it adds: its clock, and the bridge
// behind the device's endpoints, addressed by the endpoints' stable keys.
type Host interface {
	// Clock is the node's clock.
	Clock() clock.Clock
	// Running reports whether the node serves its devices: true from
	// before the bridge's start takes its first snapshot (set under
	// [Composing]) — a part bound to a running node does not move
	// (device.Device.AddPart).
	Running() bool
	// EndpointNumber is the endpoint number the node assembled the
	// endpoint with key under; false before the endpoint is assembled.
	EndpointNumber(key endpoint.SourceKey) (datatype.EndpointNumber, bool)
	// NotifyReachable tells the controllers that the endpoint with key
	// became reachable or unreachable (the ReachableChanged event and the
	// Reachable attribute); a no-op before the endpoint is assembled.
	NotifyReachable(ctx context.Context, key endpoint.SourceKey, reachable bool)
	// Rename stores name as the NodeLabel of the endpoint with key, then
	// serves and reports it; before the endpoint is assembled it stores
	// the label the assembly restores. An error is the store's refusal:
	// nothing is served (device.Device.Rename returns it).
	Rename(ctx context.Context, key endpoint.SourceKey, name string) error
	// HostName gives the endpoint with key the host's current name, served
	// as its NodeLabel while no label is written and persisted nowhere; a
	// no-op before the endpoint is assembled, whose assembly reads the
	// name from the device's Spec.
	HostName(ctx context.Context, key endpoint.SourceKey, name string)
	// AdmitParts runs move — device.Device.AddPart's structure change on
	// a device bound to this node — while the node's set of endpoints
	// changes nothing, and returns its error. check refuses a key an
	// endpoint of the node serves, itself or as a part, with the node's
	// error for it (node.ErrDuplicateKey), and is nil for any other key: a
	// part under such a key would make the node assemble two Specs under
	// one key. move may not call the host or wait for a device's queue.
	AdmitParts(move func(check func(key endpoint.SourceKey) error) error) error
	// StructureMoved tells the node that a part moved into or out of a
	// device bound to it (device.Device.AddPart), after the move: a node
	// that keeps what its devices' Specs say about their keys (node's
	// setIndex, issue #694) reads them again. It is called under the
	// device layer's composition lock, with or without the node's own
	// lock held (a move out of a bound owner into an unbound device takes
	// none of the node's), so it takes no lock and calls nothing back.
	StructureMoved()
}

// Attach binds ep — a device.Device, or a type that embeds one — to h:
// the device and its parts take h's clock (unless the host set one), start
// their queues and answer their lifecycle calls through h. It returns their
// [Detach]; ok false when ep is no device (any other node.Endpoint),
// and an error when the device is bound to a node already.
var Attach func(ep any, h Host) (detach Detach, ok bool, err error)

// Detach unbinds a device and its parts from the node and stops their queues,
// without waiting for a callback: what it returns is what the queues still have
// to run, and the callbacks' contexts end when ctx does before they ran. It is safe
// to call under the node's locks, and the same device may be attached again at once.
type Detach func(ctx context.Context) serialqueue.Drain

// Composing runs fn while no device tree's structure changes: under the
// lock device.Device.AddPart holds from its checks to its last change.
// The node flips what [Host.Running] answers inside it, so an AddPart
// either completed before the flip or sees it. fn must not call a host
// or a device. Nil until package device installs it.
var Composing func(fn func())

// OwnSpec reports whether ep's Spec is a device's own: ep is a
// device.Device or one of package device's generated types (a type switch
// devicegen writes), whose Spec is the Device's and whose keys — its own
// StableKey and its parts' — change only with its tree's structure
// ([Host.StructureMoved]). A host type that wraps a device may declare a
// Spec of its own and is not one. Nil until package device installs it.
var OwnSpec func(ep any) bool

// AheadRows returns the "Ahead of matter.js" register IDs the device
// layer's server declarations name, sorted; node.AheadRows unions them
// with the root servers' rows, the one answer a host reads.
var AheadRows func() []string
