// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	var s MemoryStore
	sii := discovery.TXTData{}
	d := Descriptor{
		Address:                   exchange.PeerAddress{FabricIndex: 1, NodeID: 9},
		OperationalAddress:        &net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540},
		DiscoveryData:             &sii,
		ReportedSessionParameters: &sessionparams.Parameters{SessionIdleInterval: 800},
	}
	for _, e := range []Descriptor{d, {Address: exchange.PeerAddress{FabricIndex: 1, NodeID: 3}}, {Address: exchange.PeerAddress{FabricIndex: 2, NodeID: 1}}} {
		if err := s.SavePeer(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	d.OperationalAddress.Port = 1 // the store kept a copy
	got, err := s.LoadPeers(context.Background(), 1)
	if err != nil || len(got) != 2 || got[0].Address.NodeID != 3 || got[1].OperationalAddress.Port != 5540 {
		t.Fatalf("LoadPeers = %+v, %v", got, err)
	}
	if err := s.DeletePeer(context.Background(), d.Address); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LoadPeers(context.Background(), 1); len(got) != 1 || s.Saves() != 3 {
		t.Fatalf("after delete %d peers, %d saves", len(got), s.Saves())
	}
}

func TestMemoryResumptionStore(t *testing.T) {
	t.Parallel()
	var s handshake.MemoryResumptionStore
	addr := exchange.PeerAddress{FabricIndex: 1, NodeID: 9}
	if ok, _ := s.DeleteResumptionRecord(context.Background(), addr); ok {
		t.Fatal("deleted a record that does not exist")
	}
	if err := s.SaveResumptionRecord(context.Background(), handshake.ResumptionRecord{Peer: addr}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.FindResumptionRecord(context.Background(), addr); !ok {
		t.Fatal("saved record not found")
	}
	if ok, _ := s.DeleteResumptionRecord(context.Background(), addr); !ok {
		t.Fatal("record not deleted")
	}
	if _, ok, _ := s.FindResumptionRecord(context.Background(), addr); ok {
		t.Fatal("deleted record found")
	}
}

// The in-memory stores implement the interfaces a Set takes.
var (
	_ Store                     = (*MemoryStore)(nil)
	_ handshake.ResumptionStore = (*handshake.MemoryResumptionStore)(nil)
)

func TestStoresImplementTheInterfaces(t *testing.T) {
	t.Parallel()
	var s Store = &MemoryStore{}
	var r handshake.ResumptionStore = &handshake.MemoryResumptionStore{}
	if _, err := s.LoadPeers(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.DeleteResumptionRecord(context.Background(), exchange.PeerAddress{}); ok || err != nil {
		t.Fatal("empty store deleted a record")
	}
}
