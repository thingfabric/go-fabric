// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/datatype"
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

// answeringConn is an mdns.QueryConn that hands every query to the test.
type answeringConn struct {
	sent chan []byte
	out  chan mdns.QueryResponse
}

func (c answeringConn) Send(msg []byte) error                { c.sent <- msg; return nil }
func (c answeringConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (answeringConn) Close() error                           { return nil }

// TestCharacterization_ResolverOnTheCache pins the bridge's resolver over
// a DNS-SD cache: an unknown node is asked for and answered with every
// address of the response, a known one is answered without a query, and
// the ended context and the closed cache are told by their errors.
func TestCharacterization_ResolverOnTheCache(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := answeringConn{sent: make(chan []byte, 16), out: make(chan mdns.QueryResponse)}
		names := discovery.NewNames(conn, slog.New(slog.DiscardHandler))
		defer func() { _ = names.Close() }()
		r := operationalNames{names}
		cfid := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
		resolve := func(ctx context.Context, id datatype.NodeID) (int, error) {
			inst, err := r.ResolveOperational(ctx, cfid, id)
			return len(inst.Addresses), err
		}
		type result struct {
			addrs int
			err   error
		}
		done := make(chan result, 1)
		go func() { n, err := resolve(t.Context(), 1); done <- result{n, err} }()
		<-conn.sent
		m := new(dns.Msg)
		m.Response = true
		q := dns.Fqdn(discovery.OperationalQName(cfid, 1))
		for _, s := range []string{
			q + " 120 SRV 0 0 5540 host.local.", q + ` 120 TXT "SII=5000"`,
			"host.local. 120 AAAA fd00::1", "host.local. 120 A 192.0.2.1",
		} {
			rr, err := dns.NewRR(s)
			if err != nil {
				t.Fatal(err)
			}
			m.Answer = append(m.Answer, rr)
		}
		b, err := m.Pack()
		if err != nil {
			t.Fatal(err)
		}
		conn.out <- mdns.QueryResponse{Msg: b}
		if got := <-done; got.err != nil || got.addrs != 2 {
			t.Fatalf("an unknown node: %+v, want both addresses", got)
		}
		if n, err := resolve(t.Context(), 1); err != nil || n != 2 || len(conn.sent) != 0 {
			t.Fatalf("a known node: %d addresses, %v, %d queries", n, err, len(conn.sent))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second/2)
		defer cancel()
		if _, err := resolve(ctx, 2); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("no answer: %v", err)
		}
		go func() { n, err := resolve(t.Context(), 3); done <- result{n, err} }()
		synctest.Wait()
		_ = names.Close()
		if got := <-done; !errors.Is(got.err, discovery.ErrClosed) {
			t.Fatalf("a closing cache: %+v", got)
		}
	})
}
