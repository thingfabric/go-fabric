// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"maps"
	"math"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	fabricdevice "thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/schema"
)

// UnknownDeviceType is the device type of an endpoint whose Descriptor has
// not named one — matter.js EndpointType.UNKNOWN_DEVICE_TYPE, DeviceTypeId(-1)
// (node/src/endpoint/type/EndpointType.ts:43 at 2fc8945be).
const UnknownDeviceType datatype.DeviceTypeID = math.MaxUint32

// rootNodeDeviceType is the RootNode device type the image's endpoint 0
// starts with (ClientNode.ts:447-450 over Node.CommonRootEndpoint,
// packages/node/src/endpoints/root.ts:314-319).
const rootNodeDeviceType datatype.DeviceTypeID = 0x0016

// Endpoint is one endpoint of the image — an endpoint of a matter.js
// ClientNode with its EndpointStructure (ClientStructure.ts:1897-1907). Its
// methods are safe for concurrent use.
type Endpoint struct {
	// version is the Matter version the peer is described in.
	version *schema.VersionProfile

	// mu is the owning Node's lock (Node.mu), shared by the structure and
	// every Endpoint and Cluster of the image; it guards this endpoint's
	// fields.
	mu     *sync.RWMutex
	number datatype.EndpointNumber

	deviceType     datatype.DeviceTypeID
	deviceRevision uint16
	hasRevision    bool
	classification schema.DeviceClass
	name           string

	owner, pendingOwner *Endpoint
	children            []*Endpoint
	installed           bool
	destroyed           bool
	clusters            map[datatype.ClusterID]*Cluster
}

// newEndpoint is the endpoint #endpointFor creates (ClientStructure.ts:1122-1148):
// "Unknown", of the unknown device type and revision, classified simple
// (EndpointType.ts:31).
func newEndpoint(mu *sync.RWMutex, version *schema.VersionProfile, number datatype.EndpointNumber) *Endpoint {
	ep := &Endpoint{version: version, mu: mu, number: number, deviceType: UnknownDeviceType, classification: schema.DeviceClassSimple, name: "Unknown", clusters: map[datatype.ClusterID]*Cluster{}}
	if number == 0 {
		ep.deviceType, ep.classification, ep.name = rootNodeDeviceType, schema.DeviceClassNode, "RootNode"
	}
	return ep
}

// Number is the endpoint number.
func (e *Endpoint) Number() datatype.EndpointNumber { return e.number }

// DeviceType is the device type the Descriptor names — the first
// application device type, else the first other one
// (ClientStructure.ts:1022-1062); [UnknownDeviceType] while none is known.
func (e *Endpoint) DeviceType() datatype.DeviceTypeID {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.deviceType
}

// Device is the generated device type ([fabricdevice.Type]) of the endpoint's
// device type — the one [Endpoint.DeviceType] reports — in the Matter version
// the peer is described in, or nil for a device type device/ does not generate
// there: the unknown device type and a manufacturer-specific or unknown id
// (see [fabricdevice.Lookup]).
//
// matter.js gives a client endpoint its type from the model
// (packages/node/src/node/client/ClientStructure.ts:1023-1062,
// this.#node.matter.deviceTypes(dt.deviceType)) and installs no generated
// device type on it; the Go view answers the generated one beside it, so a
// host reads the requirements the device layer mounts a server by. Its
// Revision is that of the version the peer is described in ([Node.Version]);
// the peer's own is [Endpoint.DeviceRevision].
func (e *Endpoint) Device() *fabricdevice.Type {
	e.mu.RLock()
	defer e.mu.RUnlock()
	t, _ := fabricdevice.Lookup(e.version, e.deviceType)
	return t
}

// DeviceRevision is the device type's revision; ok false while unknown
// (EndpointType.UNKNOWN_DEVICE_REVISION).
func (e *Endpoint) DeviceRevision() (revision uint16, ok bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.deviceRevision, e.hasRevision
}

// Classification is the device type's classification
// (schema.DeviceClassSimple, schema.DeviceClassUtility,
// schema.DeviceClassNode, …).
func (e *Endpoint) Classification() schema.DeviceClass {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.classification
}

// Name is the device type's name, "Unknown#<hex4>" for a device type the
// schema does not know, "Unknown" while none is known.
func (e *Endpoint) Name() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.name
}

// Owner is the endpoint's parent; nil for endpoint 0.
func (e *Endpoint) Owner() *Endpoint {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.owner
}

// Installed reports whether the endpoint is on the image's tree.
func (e *Endpoint) Installed() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.installed
}

// Clusters are the endpoint's ready clusters in id order.
func (e *Endpoint) Clusters() []*Cluster {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []*Cluster
	for _, id := range slices.Sorted(maps.Keys(e.clusters)) {
		if c := e.clusters[id]; c.injected != nil {
			out = append(out, c)
		}
	}
	return out
}

// Cluster is the endpoint's cluster id, nil when it has none ready and for
// a nil Endpoint — a [Node.Endpoint] the image does not hold.
func (e *Endpoint) Cluster(id datatype.ClusterID) *Cluster {
	if e == nil {
		return nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if c := e.clusters[id]; c != nil && c.injected != nil {
		return c
	}
	return nil
}

// Parts are the endpoint's installed children in number order.
func (e *Endpoint) Parts() []*Endpoint {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.partsLocked()
}

// partsLocked is Parts; the caller holds the lock.
func (e *Endpoint) partsLocked() []*Endpoint {
	out := slices.Clone(e.children)
	slices.SortFunc(out, func(a, b *Endpoint) int { return int(a.number) - int(b.number) })
	return out
}

// dropErasedParts takes the erased endpoints out of the ones below e. The
// caller holds the lock.
func (e *Endpoint) dropErasedParts() {
	e.children = slices.DeleteFunc(e.children, func(part *Endpoint) bool { return part.destroyed })
}
