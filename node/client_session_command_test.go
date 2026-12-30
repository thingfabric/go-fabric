// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"net/netip"
	"runtime"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// controllerOnClientSession commissions a device with a client stack, ends
// the device's server-stack sessions with the controller and has the
// device open a session to the controller from its client stack: the
// controller's commands then arrive on the session the device opened. edits
// change the device's configuration.
func controllerOnClientSession(t *testing.T, edits ...func(*node.Config)) (site *fabrictest.Site, p *fabrictest.Pair, ctlAddr exchange.PeerAddress) {
	t.Helper()
	ctx := parityCtx(t)
	site = tcpSite(t)
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("l:1"), Name: "l"})
	if err != nil {
		t.Fatal(err)
	}
	p = site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}, Configure: func(cfg *node.Config) {
		cfg.Client = &node.ClientConfig{}
		for _, edit := range edits {
			edit(cfg)
		}
	}}})
	fabric := oneFabric(t, p.Device)
	ctlAddr = exchange.PeerAddress{FabricIndex: fabric.FabricIndex, NodeID: p.Controller.Fabric().RootNodeID}
	if err := site.Run(ctx, func(context.Context) error {
		p.Device.Node().Sessions().CloseAllGraceful(time.Now().Add(time.Second))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	deviceConnects(t, site, p, ctlAddr)
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the device still holds %d server-stack sessions", n)
	}
	// The device's server-stack sessions are gone on its side; the
	// controller learns it from their CloseSession. Wait until the
	// controller's peer holds no open session but those the device's
	// client stack opened, so no command below can pick a session the
	// device already closed.
	waitLive(t, "the controller to drop the device's closed server-stack sessions", func() bool {
		opened := map[datatype.SessionID]bool{}
		if dp := p.Device.Node().Peers().Get(ctlAddr); dp != nil {
			for _, s := range dp.Sessions() {
				opened[s.ID()] = true
			}
		}
		for _, s := range fabrictestseam.PairOf(p).Peer().Sessions() {
			if !s.IsClosed() && !opened[s.PeerSessionID()] {
				return false
			}
		}
		return len(opened) > 0
	})
	return site, p, ctlAddr
}

// deviceConnects has the device open a session to the controller at ctlAddr
// from its client stack.
func deviceConnects(t *testing.T, site *fabrictest.Site, p *fabrictest.Pair, ctlAddr exchange.PeerAddress) {
	t.Helper()
	if err := site.Run(parityCtx(t), func(ctx context.Context) error {
		pr, err := p.Device.Node().Peers().For(ctlAddr)
		if err != nil {
			return err
		}
		// The site answers no operational record for its controller: the
		// connection process is handed the controller's address.
		done := make(chan error, 1)
		go func() {
			_, err := pr.Connect(ctx, peer.ConnectOptions{})
			done <- err
		}()
		at := p.Controller.Addr()
		hint := netip.AddrPortFrom(netip.MustParseAddr(at.IP.String()), uint16(at.Port)) //nolint:gosec // a socket's port
		for pr.HintAddresses(hint) == 0 {
			select {
			case err := <-done:
				return err
			default:
				runtime.Gosched()
			}
		}
		return <-done
	}); err != nil {
		t.Fatalf("the device's own session to the controller: %v", err)
	}
}

// clientSessionsWith is the device's client-stack sessions with addr.
func clientSessionsWith(d *fabrictest.Device, addr exchange.PeerAddress) int {
	pr := d.Node().Peers().Get(addr)
	if pr == nil {
		return 0
	}
	return len(pr.Sessions())
}

// eventuallyNoClientSession waits until the device holds no client-stack
// session with addr.
func eventuallyNoClientSession(t *testing.T, d *fabrictest.Device, addr exchange.PeerAddress) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); clientSessionsWith(d, addr) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("the invoking client-stack session outlived its command's response")
		}
		runtime.Gosched()
	}
}

// TestRollbackOnAClientSessionGetsItsResponse: an ArmFailSafe(0) that rolls
// the fabric's UpdateNOC back, sent on the session the device opened under the
// new identity, is answered there; that session, made under the identity the
// roll-back takes away, closes once the response is out.
func TestRollbackOnAClientSessionGetsItsResponse(t *testing.T) {
	site, p, ctlAddr := controllerOnClientSession(t)
	fabric := oneFabric(t, p.Device)
	if status := updateNOC(t, p, p.Controller.Fabric().FabricID, fabric.NodeID); status != 0 {
		t.Fatalf("UpdateNOC StatusCode %d, want Ok", status)
	}
	eventuallyNoClientSession(t, p.Device, ctlAddr)
	deviceConnects(t, site, p, ctlAddr)
	res, err := fabrictest.Invoke(parityCtx(t), p, 0, gencomm.ArmFailSafeRequest{})
	if err != nil {
		t.Fatalf("ArmFailSafe(0): %v", err)
	}
	resp, err := spec.DecodeStruct[gencomm.ArmFailSafeResponse](res.Fields)
	if err != nil || resp.ErrorCode != gencomm.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe(0): %+v, %v", resp, err)
	}
	if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
		t.Fatalf("the ArmFailSafe arrived on the server stack (%d sessions)", n)
	}
	eventuallyNoClientSession(t, p.Device, ctlAddr)
}

// TestCommandOnAClientSessionGetsItsResponse: a RemoveFabric and an
// UpdateNOC the controller sends on the session the device's client stack
// opened run command → hook → sweep on the device and are answered there;
// the session closes once the response is out (matter.js closes the
// invoking session after its exchange).
func TestCommandOnAClientSessionGetsItsResponse(t *testing.T) {
	t.Run("RemoveFabric", func(t *testing.T) {
		_, p, ctlAddr := controllerOnClientSession(t)
		fabric := oneFabric(t, p.Device)
		res, err := fabrictest.Invoke(parityCtx(t), p, 0, spec.CustomRequest{Cluster: ocCluster, Command: opcreds.CmdRemoveFabric, Fields: opcreds.RemoveFabricRequest{FabricIndex: fabric.FabricIndex}})
		if status := nocStatus(t, res, err); status != 0 {
			t.Fatalf("RemoveFabric StatusCode %d, want Ok", status)
		}
		if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
			t.Fatalf("the RemoveFabric arrived on the server stack (%d sessions)", n)
		}
		eventuallyNoClientSession(t, p.Device, ctlAddr)
	})
	t.Run("UpdateNOC", func(t *testing.T) {
		_, p, ctlAddr := controllerOnClientSession(t)
		fabric := oneFabric(t, p.Device)
		if status := updateNOC(t, p, p.Controller.Fabric().FabricID, fabric.NodeID); status != 0 {
			t.Fatalf("UpdateNOC StatusCode %d, want Ok", status)
		}
		if n := len(p.Device.Node().Sessions().Sessions()); n != 0 {
			t.Fatalf("the UpdateNOC arrived on the server stack (%d sessions)", n)
		}
		eventuallyNoClientSession(t, p.Device, ctlAddr)
	})
}
