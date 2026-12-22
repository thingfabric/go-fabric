// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// TestControllerLinks (#834): Links finds the controller's commissioned
// nodes by node id — it reads a paired switch's Binding and ACL — knows no
// other node, and is nil once Close has begun.
func TestControllerLinks(t *testing.T) {
	t.Parallel()
	sw, err := device.NewOnOffLightSwitch(context.Background(), device.Options{StableKey: device.StringKey("switch"), Name: "switch"})
	if err != nil {
		t.Fatal(err)
	}
	site, _, c, n := sitePair(t, fabrictest.Topology{Bridged: []node.Endpoint{sw}}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	addr, _ := n.PeerAddress()
	ep, _ := sw.EndpointNumber()
	var s link.State
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		s, err = c.Links().Read(ctx, link.Endpoint{Node: addr.NodeID, Endpoint: ep}, addr.NodeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Bindings[ep]; !ok || len(s.ACL[addr.NodeID].Entries) != 1 {
		t.Fatalf("state %+v, want the switch's Binding list and the administrator's entry", s)
	}
	if _, err := c.Links().Read(ctx, link.Endpoint{Node: addr.NodeID + 1, Endpoint: ep}); !errors.Is(err, link.ErrUnknownNode) {
		t.Errorf("another node: %v, want ErrUnknownNode", err)
	}
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	if c.Links() != nil {
		t.Error("Links after Close is not nil")
	}
}
