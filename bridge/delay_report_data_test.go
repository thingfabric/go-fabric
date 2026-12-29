// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/paritytest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestInvokeDelayReportDataDefersSubscriptions: an InvokeRequest's
// DelayReportData holds off the reports of the subscriptions that select
// the command's endpoint by DelayMinMs (matter.js InteractionServer
// #deferReports; connectedhomeip's TC-IDM-1.5), and leaves the others alone.
func TestInvokeDelayReportDataDefersSubscriptions(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newReachabilityBridge(t, &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x0100})
		var mu sync.Mutex
		reported := map[uint32]int{}
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, func(_ context.Context, sub *subscription.Subscription, _ []im.ConcreteAttributePath) {
			mu.Lock()
			reported[sub.ID]++
			mu.Unlock()
		}, nil)
		path := func(ep datatype.EndpointNumber) im.ConcreteAttributePath {
			return im.ConcreteAttributePath{Endpoint: ep, Cluster: 0x0006, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		}
		held, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path(7)}})
		if err != nil {
			t.Fatal(err)
		}
		free, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 2, PeerNodeID: 2, SessionID: 2, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path(8)}})
		if err != nil {
			t.Fatal(err)
		}
		attachSpied(b, mgr)

		start := time.Now()
		toggle := func(ep datatype.EndpointNumber) im.InvokeRequest {
			return im.InvokeRequest{
				Invokes:         []im.CommandInvocation{{Path: im.ConcreteCommandPath{Endpoint: ep, Cluster: 0x0006, Command: 2}}},
				DelayReportData: &im.DelayReportData{DelayMinMs: 1000},
			}
		}
		// A command that cannot be dispatched — endpoint 8 serves no OnOff
		// here — defers nothing (im.DispatchEndpoints).
		b.deferReportsFor(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), deferDispatcher{}, toggle(8))
		b.deferReportsFor(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), deferDispatcher{}, toggle(7))
		mgr.OnAttributeChanged(path(7))
		mgr.OnAttributeChanged(path(8))
		subscriptionseam.Of(mgr).Tick(context.Background(), start.Add(500*time.Millisecond))
		mu.Lock()
		if reported[held.ID] != 0 || reported[free.ID] != 1 {
			t.Errorf("at 0.5 s: reports %v, want only the other endpoint's subscription", reported)
		}
		mu.Unlock()
		subscriptionseam.Of(mgr).Tick(context.Background(), start.Add(1100*time.Millisecond))
		mu.Lock()
		defer mu.Unlock()
		if reported[held.ID] != 1 {
			t.Errorf("at 1.1 s: the deferred subscription reported %d times, want 1", reported[held.ID])
		}
	})
}

// deferDispatcher resolves OnOff on endpoint 7 only.
type deferDispatcher struct{ paritytest.Dispatcher }

func (deferDispatcher) CommandPathStatus(p im.ConcreteCommandPath) contract.Status {
	if p.Endpoint == 7 && p.Cluster == 0x0006 {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedEndpoint
}
