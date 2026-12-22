// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// ErrClusterNotServed is a typed server asked of a device that does not
// serve its cluster ([ServerOf]).
var ErrClusterNotServed = errors.New("device: the device does not serve the cluster")

// ServerOf returns d's typed server of the cluster S types — the generated
// <cluster>def.Server — over the server d mounts for that cluster (the
// kit's, the generated one or the host's HostServer), its …Async
// callbacks on d's goroutine:
//
//	srv, err := device.ServerOf[onoffdef.Server](d)
//
// It is the typed accessor of a cluster on any device, a part or a device
// held as its *Device, as the accessor of each cluster of a device type
// (OnOffLight.OnOff) is on the typed device; a typed server is reached
// through its device only, so it is always bound to a server of its own
// cluster. [ErrClusterNotServed] when d — or a nil d — does not serve the
// cluster.
func ServerOf[S any, P interface {
	*S
	specserver.Typed
}](d *Device) (P, error) {
	var zero S
	id := P(&zero).ClusterID() // a value receiver too: never through a nil pointer
	if d == nil {
		return nil, fmt.Errorf("%w: cluster 0x%04X on no device", ErrClusterNotServed, id)
	}
	srv := d.Server(id)
	if srv == nil {
		return nil, fmt.Errorf("%w: cluster 0x%04X", ErrClusterNotServed, id)
	}
	return wrapseam.Of[S, P](srv, d.queue)
}

// accessor is [ServerOf] for the typed accessors of a device type: nil
// when d does not serve the cluster.
func accessor[S any, P interface {
	*S
	specserver.Typed
}](d *Device) P {
	p, _ := ServerOf[S, P](d)
	return p
}
