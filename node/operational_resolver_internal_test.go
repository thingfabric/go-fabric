// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// A DNS-SD cache is the bridge's operational resolver through the node's
// adapter.
var _ bridge.OperationalResolver = operationalNames{}

// nopQueryConn is an mdns.QueryConn that sends nothing and receives
// nothing.
type nopQueryConn struct{ out chan mdns.QueryResponse }

func (nopQueryConn) Send([]byte) error                      { return nil }
func (c nopQueryConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (nopQueryConn) Close() error                           { return nil }

func testCache(t *testing.T) *discovery.Names {
	t.Helper()
	n := discovery.NewNames(nopQueryConn{out: make(chan mdns.QueryResponse)}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { _ = n.Close() })
	return n
}

// TestResolverCacheIsTheClientStacks: the operational resolver looks
// peers up in the cache a client stack brings — the configured stack's
// first, then the one a site gave the peer path, then the peer path's
// built stack's — and in none when no stack brings one, where the node
// opens its own at Start.
func TestResolverCacheIsTheClientStacks(t *testing.T) {
	t.Parallel()
	configured, site, built := testCache(t), testCache(t), testCache(t)
	cases := []struct {
		name string
		n    *Node
		want *discovery.Names
	}{
		{"configured stack", &Node{client: &clientStack{names: configured}, peerClient: peerClient{template: ClientConfig{Names: site}}}, configured},
		{"site's peer path", &Node{peerClient: peerClient{template: ClientConfig{Names: site}, cs: &clientStack{names: built}}}, site},
		{"built peer path", &Node{peerClient: peerClient{cs: &clientStack{names: built}}}, built},
		{"none", &Node{}, nil},
	}
	for _, c := range cases {
		c.n.peerClient.mu.Lock()
		got := c.n.resolverCacheLocked()
		c.n.peerClient.mu.Unlock()
		if got != c.want {
			t.Errorf("%s: resolver cache %p, want %p", c.name, got, c.want)
		}
	}
}

// TestOperationalInstanceOfMapsTheTXTIntervals: the adapter hands the
// bridge the addresses as socket addresses and the TXT record's SII, SAI
// and SAT as the stated intervals; a key the record leaves out stays zero,
// not stated.
func TestOperationalInstanceOfMapsTheTXTIntervals(t *testing.T) {
	t.Parallel()
	sii, sat := 5*time.Second, 2*time.Second
	got := operationalInstanceOf(discovery.OperationalInstance{
		Addresses: []discovery.Address{{IP: netip.MustParseAddr("fd00::20"), Port: 5540}},
		TXT:       discovery.TXTData{SII: &sii, SAT: &sat},
	})
	if len(got.Addresses) != 1 || got.Addresses[0].String() != "[fd00::20]:5540" {
		t.Errorf("addresses %v, want [fd00::20]:5540", got.Addresses)
	}
	if want := (sessionparams.Intervals{Idle: sii, ActiveThreshold: sat}); got.Intervals != want {
		t.Errorf("intervals %+v, want %+v", got.Intervals, want)
	}
	if empty := operationalInstanceOf(discovery.OperationalInstance{}); empty.Intervals != (sessionparams.Intervals{}) || len(empty.Addresses) != 0 {
		t.Errorf("no TXT, no address: %+v, want zero", empty)
	}
}
