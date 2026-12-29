// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// eventListingServer is a gateServer that lists its events.
type eventListingServer struct {
	gateServer
	events []datatype.EventID
}

// MatterDescribe implements [contract.ClusterServer].
func (s *eventListingServer) MatterDescribe() contract.ClusterDescription {
	d := s.gateServer.MatterDescribe()
	d.Events = s.events
	return d
}

// TestEventPathStatusWithoutEvent: a path that names no event exists where
// the cluster has an event a wildcard event path selects. matter.js
// registers a wildcard event path per event of the cluster type
// (packages/protocol/src/action/server/EventReadResponse.ts:277-284 at
// 2fc8945be, `for (const event of cluster.type.events)` at :279), so a
// cluster without events registers nothing and counts as no existent path
// (:104-110). A server whose description lists no event has none
// ([contract.ClusterDescription]): neither shape of path exists on it, as a
// concrete event the cluster type lacks is UnsupportedEvent (:216-218).
func TestEventPathStatusWithoutEvent(t *testing.T) {
	t.Parallel()
	withEvents := &eventListingServer{gateServer: gateServer{id: 0x0028}, events: []datatype.EventID{0x01}} // an event other than 0, the id a path without one carries
	without := &eventListingServer{gateServer: gateServer{id: 0x0006}, events: nil}
	unlisted := &gateServer{id: 0x0008}
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{withEvents, without, unlisted}}}))
	at := func(ep datatype.EndpointNumber, cluster datatype.ClusterID) im.ConcreteEventPath {
		return im.ConcreteEventPath{Endpoint: ep, Cluster: cluster, HasEndpoint: true, HasCluster: true}
	}
	for _, c := range []struct {
		name string
		path im.ConcreteEventPath
		want contract.Status
	}{
		{"cluster with an event", at(2, 0x0028), contract.StatusSuccess},
		{"cluster listing no event", at(2, 0x0006), contract.StatusUnsupportedEvent},
		{"cluster without an event lister", at(2, 0x0008), contract.StatusUnsupportedEvent},
		{"event of a cluster without an event lister", im.ConcreteEventPath{Endpoint: 2, Cluster: 0x0008, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true}, contract.StatusUnsupportedEvent},
		{"cluster the endpoint lacks", at(2, 0x0300), contract.StatusUnsupportedCluster},
		{"endpoint the node lacks", at(9, 0x0028), contract.StatusUnsupportedEndpoint},
	} {
		if got := d.EventPathStatus(c.path); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
