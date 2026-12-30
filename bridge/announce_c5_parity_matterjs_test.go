// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAnnounceIgnoresTheReassemblyCallersRequest: an endpoint a reassembly
// adds is announced to every subscriber whatever request the reassembly's
// caller runs under — a host that reassembles from a command handler passes
// the handler's ctx, which carries the invoking subject's access check. Here
// that check refuses every path; the subscriber still hears the new
// endpoint's OnOff. matter.js
// packages/node/src/node/integration/ProtocolService.ts:290-296 at 2fc8945be
// takes the list from cluster.type.attributes and emits attrsChanged — no
// requester decides it.
func TestAnnounceIgnoresTheReassemblyCallersRequest(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv, err := onoff.New(onoff.Config{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		plug := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 5}
		plug.PublishClusterServers([]contract.ClusterServer{srv})
		var mu sync.Mutex
		withPlug := false
		snap := func(context.Context) (*endpoint.Topology, error) {
			mu.Lock()
			defer mu.Unlock()
			eps := []*endpoint.Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 2, Aggregator: true}}
			if withPlug {
				eps = append(eps, plug)
			}
			return &endpoint.Topology{Version: versiontest.Profile(), Endpoints: eps}, nil
		}
		b := newStartedBridgeWithSnapshotter(t, snap)
		var reported []im.ConcreteAttributePath
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, func(_ context.Context, _ *subscription.Subscription, paths []im.ConcreteAttributePath) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, paths...)
		}, nil)
		attachSpied(b, mgr)
		onOff := im.ConcreteAttributePath{Endpoint: 5, Cluster: onoffdef.ClusterID, Attribute: onoffdef.AttrOnOff, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			FabricIndex: 1, PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{onOff},
		}); err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		withPlug = true
		mu.Unlock()
		refusing := im.WithAuthority(t.Context(), func(datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
			return contract.StatusUnsupportedAccess
		})
		if err := b.Reassemble(refusing); err != nil {
			t.Fatalf("Reassemble: %v", err)
		}
		subscriptionseam.Of(mgr).Tick(t.Context(), time.Now().Add(time.Minute))
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(reported, onOff) {
			t.Errorf("the added endpoint's OnOff was not announced under a caller's refusing access check (reported: %v)", reported)
		}
	})
}
