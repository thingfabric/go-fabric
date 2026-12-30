// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestControllerLinks (#834): Links finds the controller's commissioned
// nodes by node id — it reads a paired switch's Binding and ACL, and has the
// same from its image — knows no other node, and is nil once Close has begun.
func TestControllerLinks(t *testing.T) {
	t.Parallel()
	sw, err := device.NewOnOffLightSwitch(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("switch"), Name: "switch"})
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
		s, err = c.Links().Read(ctx, link.Query{Bindings: []datatype.NodeID{addr.NodeID}, ACLs: []datatype.NodeID{addr.NodeID}}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := s.Nodes[addr.NodeID]
	if _, ok := got.Bindings[ep]; !ok || len(got.ACL.Entries) != 1 {
		t.Fatalf("state %+v, want the switch's Binding list and the administrator's entry", got)
	}
	if s, err := c.Links().Read(ctx, link.Query{Bindings: []datatype.NodeID{addr.NodeID + 1}}, nil); err != nil || !s.Nodes[addr.NodeID+1].Unknown {
		t.Errorf("another node: %+v %v, want it unknown", s, err)
	}
	links := c.Links()
	if err := site.Eventually(ctx, "the switch in the images", func() bool {
		image := links.Image()
		return image.FromImage && len(image.Nodes) == 1 && reflect.DeepEqual(image.Nodes, s.Nodes)
	}); err != nil {
		t.Fatalf("%v: %+v", err, links.Image())
	}
	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	if c.Links() != nil {
		t.Error("Links after Close is not nil")
	}
	if s := links.Image(); len(s.Nodes) != 0 {
		t.Errorf("the images after Close: %+v, want none", s)
	}
}
