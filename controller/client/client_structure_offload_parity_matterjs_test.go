// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/ClientStructureOffloadTest.ts
// at 2fc8945be: the controller applying a multi-cluster priming report, and
// an event of the same interaction delivered to its observers. matter.js
// queues the work a report brings and runs it one job at a time (mutate with
// its MutateContext, ClientStructure.ts:417-513); the Go node applies the
// report under its lock, so the port asserts what the queue must not lose.
// matter.js mounts the switch on the root endpoint; the Go root serves no
// Switch, so
// the port's switch is a bridged GenericSwitch (momentary, with release).
package client_test

import (
	"context"
	"sync"
	"testing"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/client/interaction"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

func TestClientStructureOffloadParity(t *testing.T) {
	t.Parallel()

	t.Run("applies all values from a multi-cluster subscription priming", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		if v, ok := imageValue(cp.node, cp.lightPath(onoffdef.ClusterID, onoffdef.AttrOnOff)); !ok || v.El.Bool {
			t.Fatalf("the light's OnOff %v %v, want false", v.El.Bool, ok)
		}
		v, ok := imageValue(cp.node, attributePath(0, basicinfo.ClusterID, basicinfo.AttrDataModelRevision))
		if !ok || v.El.IsContainer || v.El.IsNull {
			t.Fatalf("DataModelRevision %+v %v, want a number", v.El, ok)
		}
	})

	t.Run("delivers events emitted during the same interaction as attribute data", func(t *testing.T) {
		t.Parallel()
		site := quietSite(t)
		sw, err := device.NewGenericSwitch(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("switch:1"), Name: "switch:1"},
			swdef.Declare{Features: swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease})
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var presses []any
		p := site.UncommissionedPair(fabrictest.PairOptions{
			Device: fabrictest.Topology{Bridged: []node.Endpoint{sw}},
			Controller: fabrictest.ControllerOptions{Observe: func(r *client.Registry) {
				observeHooks(r, nodeHooks{Event: func(_ datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, _ interaction.EventData, v any) {
					if cluster == swdef.ClusterID && event == swdef.EventInitialPress {
						mu.Lock()
						presses = append(presses, v)
						mu.Unlock()
					}
				}})
			}},
		})
		n, err := p.Controller.CommissionNode(parityCtx(t), p.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
		if err != nil {
			t.Fatal(err)
		}
		if err := site.Eventually(parityCtx(t), "the default subscription", n.SubscriptionActive); err != nil {
			t.Fatal(err)
		}
		ep, _ := p.Device.EndpointOf("switch:1")
		if err := sw.Switch().RecordInitialPress(context.Background(), swdef.InitialPressEvent{NewPosition: 1}); err != nil {
			t.Fatal(err)
		}
		if err := site.Eventually(parityCtx(t), "the InitialPress event", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(presses) > 0
		}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := presses[0].(swdef.InitialPressEvent); !ok || ev.NewPosition != 1 {
			t.Fatalf("InitialPress %#v, want NewPosition 1", presses[0])
		}
		if n.Endpoint(ep) == nil {
			t.Fatal("the switch endpoint is not in the image")
		}
	})
}
