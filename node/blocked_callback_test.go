// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"sync"
	"testing"

	levelcontroldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestABlockedHostCallbackKeepsNoValueFromTheWire: behind a host's inline callback
// that does not return, a device's and a node's one alike, a subscriber is told the
// last value the host set.
func TestABlockedHostCallbackKeepsNoValueFromTheWire(t *testing.T) {
	t.Parallel()
	for name, block := range map[string]func(n *node.Node, d *dimmable, hang func()){
		"OnChanged": func(_ *node.Node, d *dimmable, hang func()) {
			d.light.OnChanged(levelcontroldef.ClusterID, func(context.Context, contract.Change) { hang() })
		},
		"Observe": func(n *node.Node, _ *dimmable, hang func()) {
			n.Observe(node.Observers{OnAttributeChanged: func(context.Context, node.AttributeChange) { hang() }})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := quietSite(t)
			d := newDimmable(t, nil, false)
			pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{d.light}}})
			ep, ok := endpointOf(t, pair.Device.Node(), "light")
			if !ok {
				t.Fatal("the light is not served")
			}
			reported := subscribeLevel(t, pair, ep)
			release := make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			t.Cleanup(free)
			block(pair.Device.Node(), d, func() { <-release })
			if err := within(t, "the host's Sets", func() error {
				for level := uint8(20); level <= 200; level++ {
					if err := d.hostSet(level); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, site, "the last level", func() bool {
				got := reported.get()
				return len(got) > 0 && got[len(got)-1] == 200
			})
		})
	}
}
