// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/ClientNodeConfigurationVersionTest.ts
// at effbe2151: the controller signals a peer's ConfigurationVersion bump —
// matter.js lifecycle.configurationVersionChanged, client.Node.OnConfigurationVersionChanged.
package client_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

func TestClientNodeConfigurationVersionParity(t *testing.T) {
	t.Parallel()
	t.Run("emits configurationVersionChanged on the peer when the node bumps ConfigurationVersion", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var changed []uint16
		cp := newClientPair(t, clientPairOptions{controller: fabrictest.ControllerOptions{Observe: func(r *client.Registry) {
			observeHooks(r, nodeHooks{ConfigurationVersionChanged: func(ep *client.Endpoint) {
				mu.Lock()
				changed = append(changed, uint16(ep.Number()))
				mu.Unlock()
			}})
		}}})
		if err := cp.pair.Device.Act(func(n *node.Node) error {
			n.Bridge().IncreaseNodeConfigurationVersion(context.Background())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		cp.eventually(t, "configurationVersionChanged", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(changed) > 0
		})
		mu.Lock()
		defer mu.Unlock()
		if changed[0] != 0 {
			t.Fatalf("the change was signalled on endpoint %d, want the root", changed[0])
		}
	})
}
