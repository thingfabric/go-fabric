// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// loopbackManager is a manager serving a loopback socket.
func loopbackManager(t *testing.T) (*exchange.Manager, *net.UDPAddr) {
	t.Helper()
	l, err := udp.New(udp.Config{LocalAddr: "127.0.0.1:0", PreferIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := exchange.NewManager(l, exchange.Config{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = l.ServeOrdered(ctx, message.SessionOrderKey, func(buf []byte, src *net.UDPAddr, _ func()) { mgr.HandleMessage(buf, route.FromUDPAddr(src)) })
	}()
	t.Cleanup(func() {
		_ = mgr.Close(context.Background())
		cancel()
		<-served
	})
	return mgr, l.LocalAddr()
}

// TestContextWiring: with Fabrics the commissioner answers CASE a peer
// opens to it and the session joins the peer set (matter.js's CaseServer
// beside the peer set, SecureChannelProtocol.ts:95-99, PeerSet.ts:113-125);
// Interaction binds the registry; Close removes the responder.
func TestContextWiring(t *testing.T) {
	t.Parallel()
	mgr, addr := loopbackManager(t)
	authority, err := ca.New(context.Background(), ca.Config{Store: &ca.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	fabric, err := NewFabric(context.Background(), authority, FabricConfig{FabricID: testFabricID, RootNodeID: controllerNodeID, VendorID: 0xFFF1})
	if err != nil {
		t.Fatal(err)
	}
	names := discovery.NewNames(newFakeMDNS(), discard())
	t.Cleanup(func() { _ = names.Close() })
	resumption := &handshake.MemoryResumptionStore{}
	set, err := peer.NewSet(peer.Context{Exchanges: mgr, Names: names, Fabrics: fabric.Lookup, Resumption: resumption})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { set.Close(context.Background()) })
	reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{})
	// A Context without a trust store is refused: checking no chain is
	// attestation.Unchecked(), named, never a field left unset.
	if _, err := New(Context{Exchanges: mgr, Peers: set, Subscriptions: reg}); err == nil {
		t.Fatal("New accepted a Context without Attestation")
	}
	com, err := New(Context{Exchanges: mgr, Peers: set, Attestation: attestation.Unchecked(), Subscriptions: reg, Fabrics: []*Fabric{fabric}, Resumption: resumption})
	if err != nil {
		t.Fatal(err)
	}

	// A node of the fabric, its NOC from the same CA.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := key.PublicKey.Bytes()
	noc, err := authority.GenerateNOC(context.Background(), pub, testFabricID, datatype.NodeID(commissionedNode), nil)
	if err != nil {
		t.Fatal(err)
	}
	id := *fabric.Identity
	id.NOC, id.Signer, id.NodeID, id.FabricIndex = noc, key, datatype.NodeID(commissionedNode), 2
	nodeFabric := handshake.Fabric{Identity: &id, RootPublicKey: fabric.RootPublicKey, Verifier: fabric.Verifier}
	nodeMgr, _ := loopbackManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, _, err := handshake.CASE(ctx, nodeMgr, route.FromUDPAddr(addr), nodeFabric, controllerNodeID, handshake.CASEOptions{}); err != nil {
		t.Fatalf("CASE to the commissioner: %v", err)
	}
	var p *peer.Peer
	eventually(t, "the inbound session in the peer set", func() bool {
		p = set.Get(fabric.AddressOf(datatype.NodeID(commissionedNode)))
		return p != nil && p.HasSession()
	})
	if addr, ok := com.Interaction(p).Provider().PeerAddress(); !ok || addr != p.Address() {
		t.Fatalf("Interaction peer address %+v", addr)
	}
	// The responder hands its session over at the Success's first
	// transmission and saves the record after (as matter.js
	// CaseServer.ts:341, :367 at 2fc8945be), so the record follows.
	eventually(t, "a resumption record of the inbound session", func() bool {
		_, ok, _ := resumption.FindResumptionRecord(context.Background(), fabric.AddressOf(datatype.NodeID(commissionedNode)))
		return ok
	})
	com.Close()
	short, cancelShort := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelShort()
	if _, _, err := handshake.CASE(short, nodeMgr, route.FromUDPAddr(addr), nodeFabric, controllerNodeID, handshake.CASEOptions{}); err == nil {
		t.Fatal("CASE succeeded after Close")
	}
}
