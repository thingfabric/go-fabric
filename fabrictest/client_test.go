// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// TestDeviceClientStackOnTheSite: two devices commissioned onto one
// controller's fabric reach each other over CASE on the site. Device A's
// client stack (node.Client, on the site's network and DNS-SD) opens a
// session to device B and toggles B's light, which B's access control
// grants A's node id Operate on.
func TestDeviceClientStackOnTheSite(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	ctx := testContext(t)
	c := site.AddController(fabrictest.ControllerOptions{})
	a := site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) { cfg.Client = &node.ClientConfig{} }})
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light:1"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	b := site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{light}})
	if _, err := c.Commission(ctx, a, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commission(ctx, b, fabrictest.CommissionOptions{}); err != nil {
		t.Fatal(err)
	}
	if b.Node().Peers() != nil {
		t.Fatal("device B has a client stack without node.Config.Client")
	}
	fa := onlyFabric(ctx, t, a)
	fb := onlyFabric(ctx, t, b)
	if err := b.Node().Store().ReplaceACL(ctx, fb.FabricIndex, []store.ACLEntry{
		{FabricIndex: fb.FabricIndex, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(bridgetest.DefaultControllerNodeID)}},
		{FabricIndex: fb.FabricIndex, Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{uint64(fa.NodeID)}},
	}); err != nil {
		t.Fatal(err)
	}
	ep, ok := b.EndpointOf("light:1")
	if !ok {
		t.Fatal("the light has no endpoint")
	}
	p, err := a.Node().Peers().For(exchange.PeerAddress{FabricIndex: fa.FabricIndex, NodeID: fb.NodeID})
	if err != nil {
		t.Fatal(err)
	}
	ia := interaction.ForPeer(p, interaction.Config{Clock: site.Clock()})
	err = site.Run(ctx, func(ctx context.Context) error {
		_, err := ia.Invoke(ctx, ep, onoffdef.ToggleRequest{}, interaction.InvokeOptions{})
		return err
	})
	if err != nil {
		t.Fatalf("device A's Toggle on device B: %v", err)
	}
	if v, _ := light.OnOff().Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), onoffdef.AttrOnOff); v != true {
		t.Fatalf("B's light OnOff %v after A's Toggle", v)
	}
}

// onlyFabric is the device's one fabric.
func onlyFabric(ctx context.Context, t *testing.T, d *fabrictest.Device) node.FabricInfo {
	t.Helper()
	fabrics, err := d.Node().FabricInfos(ctx)
	if err != nil || len(fabrics) != 1 {
		t.Fatalf("device %d fabrics %+v, %v", d.Index(), fabrics, err)
	}
	return fabrics[0]
}
