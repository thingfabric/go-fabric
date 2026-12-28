// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netdiag

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
)

type noTransport struct{}

func (noTransport) Open(context.Context, brdiscovery.Entry) (Source, bool, error) {
	return nil, false, nil
}

// deafConn is a DNS-SD socket on which nothing arrives.
type deafConn struct{ out chan mdns.QueryResponse }

func (deafConn) Send([]byte) error                      { return nil }
func (c deafConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (deafConn) Close() error                           { return nil }

// newTestService is a service on an empty registry.
func newTestService(t *testing.T) *Service {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	names := discovery.NewNames(deafConn{make(chan mdns.QueryResponse)}, log)
	registry := brdiscovery.New(names, brdiscovery.Config{Logger: log})
	s := New(Config{Registry: registry, Transports: []Transport{noTransport{}}, Logger: log})
	t.Cleanup(func() {
		_ = s.Close(context.Background())
		registry.Close()
		_ = names.Close()
	})
	return s
}

// TestAskOfARemovedRouter: a border router that left the registry after it was
// listed leaves nothing behind, whose removal nobody would report any more.
func TestAskOfARemovedRouter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newTestService(t)
		gone := brdiscovery.Entry{ExtAddress: "AAAAAAAAAAAAAAAA", ExtPanID: "1122334455667788", Addresses: []netip.Addr{netip.MustParseAddr("fd00::1")}}
		if r := s.askListed(gone, false); r != nil {
			t.Errorf("asked: %+v", r)
		}
		synctest.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.routers) != 0 || len(s.waiting) != 0 || s.opening != 0 {
			t.Errorf("%d kept, %d waiting, %d opening", len(s.routers), len(s.waiting), s.opening)
		}
	})
}

// TestForcedWaitsPastAnUnforced: a collection an unforced caller started while
// a forced one waited is waited for too, and followed by a forced one.
func TestForcedWaitsPastAnUnforced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newTestService(t)
		const network = "1122334455667788"
		first := &collection{first: make(chan struct{}), done: make(chan struct{})}
		second := &collection{first: make(chan struct{}), done: make(chan struct{})}
		s.mu.Lock()
		s.running[network] = first
		s.mu.Unlock()
		answered := make(chan Batch, 1)
		go func() {
			b, _, _ := s.Fetch(t.Context(), network, true)
			answered <- b
		}()
		synctest.Wait()
		s.mu.Lock()
		s.running[network] = second // the unforced caller came first
		close(first.done)
		s.mu.Unlock()
		synctest.Wait()
		stale := Batch{ExtPANID: network, NetworkName: "stale"}
		s.publish(second, stale, true)
		if b := <-answered; b.Partial != ReasonBorderRouterUnreachable {
			t.Errorf("the forced caller got %+v", b)
		}
	})
}
