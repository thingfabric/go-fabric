// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"testing"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
)

// The requests a controller sends on the session the device opened are
// served by the bridge's own server, as matter.js serves every session of a
// node with one (packages/node/src/node/server/InteractionServer.ts:240-268
// at effbe2151). Each case shows what the client stack's server did not do.

// TestReadOnAClientSessionReportsEvents: an event read is answered from the
// node's event log.
func TestReadOnAClientSessionReportsEvents(t *testing.T) {
	_, p, _ := controllerOnClientSession(t)
	events, err := fabrictest.Events(parityCtx(t), p, im.ConcreteEventPath{Cluster: basicinfo.ClusterID, Event: basicinfo.EventStartUp, HasEndpoint: true, HasCluster: true, HasEvent: true})
	if err != nil || len(events) == 0 {
		t.Fatalf("StartUp events %+v, %v; want the device's", events, err)
	}
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the read arrived on the server stack (%d sessions)", n)
	}
}
