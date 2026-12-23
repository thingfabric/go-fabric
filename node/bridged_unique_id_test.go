// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
)

// TestAddRefusesASharedUniqueID: a device whose stated UniqueID a device of
// the node already serves is refused by the reassembly, in whatever
// partition, and the node serves what it served. As after every refused
// reassembly the set holds the device until the host removes it; with a
// UniqueID of its own it is then served.
func TestAddRefusesASharedUniqueID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	lamp := func(key, uid string) *device.Device {
		d, err := device.New(ctx, device.OnOffLightType(), device.Options{StableKey: endpoint.StringKey(key)},
			bdbidef.Declare{Initial: bdbidef.Patch{UniqueId: &uid}})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	n := newNode(t, minimalConfig(openDB(t, t.TempDir()+"/node.db")))
	if err := n.Aggregator().Add(ctx, lamp("a", "own")); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, agg := range []*node.Partition{n.Aggregator().Partition(node.Scope), n.Aggregator().Partition("p")} {
		if err := agg.Add(ctx, lamp("b", "own")); !errors.Is(err, endpoint.ErrUniqueIDShared) {
			t.Errorf("Add of a second device with the UniqueID: %v, want ErrUniqueIDShared", err)
		}
		if _, held := endpointOf(t, n, "b"); held {
			t.Error("the refused device has an endpoint")
		}
		if err := agg.Remove(ctx, endpoint.StringKey("b")); err != nil {
			t.Fatal(err)
		}
	}
	if _, held := endpointOf(t, n, "a"); !held {
		t.Error("the refusal took the first device's endpoint")
	}
	if err := n.Aggregator().Add(ctx, lamp("b", "another")); err != nil {
		t.Errorf("Add with a UniqueID of its own: %v", err)
	}
	if _, held := endpointOf(t, n, "b"); !held {
		t.Error("the device with a UniqueID of its own has no endpoint")
	}
}
