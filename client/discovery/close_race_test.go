// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/mdns"
)

// closingConn is a connection that reports a send after its Close.
type closingConn struct {
	t      *testing.T
	out    chan mdns.QueryResponse
	closed atomic.Bool
}

func (c *closingConn) Send([]byte) error {
	if c.closed.Load() {
		c.t.Error("a query was sent on the closed connection")
	}
	return nil
}
func (c *closingConn) Responses() <-chan mdns.QueryResponse { return c.out }
func (c *closingConn) Close() error                         { c.closed.Store(true); return nil }

// TestEveryUseAgainstClose runs packets, timers, reads, watches, views,
// searches, browses and discoveries against each other and closes the
// cache in the middle. For the race detector and the stress run: every
// call returns, no two callbacks run at once, and once Close returned no
// callback begins and nothing is sent.
func TestEveryUseAgainstClose(t *testing.T) {
	t.Parallel()
	for round := range 20 {
		conn := &closingConn{t: t, out: make(chan mdns.QueryResponse)}
		clk := clocktest.New(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
		n := discovery.NewNamesOn(conn, nil, clk, func() uint32 { return 0 })
		scanner := discovery.NewScanner(n)
		ctx, cancel := context.WithCancel(t.Context())
		var running atomic.Int32
		var closed atomic.Bool
		callback := func(discovery.NameState) {
			if closed.Load() {
				t.Error("a callback began after Close")
			}
			if running.Add(1) != 1 {
				t.Error("two callbacks at once")
			}
			n.Has(chInstA)
			running.Add(-1)
		}
		wantClosed := func(err error) {
			if err != nil && !errors.Is(err, discovery.ErrClosed) && !errors.Is(err, context.Canceled) {
				t.Errorf("got %v", err)
			}
		}
		packets := make([]mdns.QueryResponse, 0, 8)
		for i := range 4 {
			inst, host := fmt.Sprintf("%016X.%s", i, chType), fmt.Sprintf("h%d.local", i%2)
			packets = append(packets,
				response(t, srv(inst, host), txt(inst, `"D=1" "CM=1"`), aaaa(host, fmt.Sprintf("fd00::%d", i+1)), ptr(chType, inst)),
				response(t, goodbye(srv(inst, host)), goodbye(aaaa(host, "fd00::1"))))
		}
		var wg sync.WaitGroup
		loop := func(fn func(i int)) {
			wg.Go(func() {
				for i := range 100 {
					fn(i)
				}
			})
		}
		loop(func(i int) {
			select {
			case conn.out <- packets[i%len(packets)]:
			case <-ctx.Done():
			}
		})
		loop(func(int) { clk.Advance(700 * time.Millisecond) })
		loop(func(int) {
			for _, nm := range n.DiscoveredNames() {
				nm.Records()
				nm.Parameters()
			}
			scanner.Discovered(discovery.AnyCommissionable())
		})
		loop(func(int) {
			stop := n.Watch([]string{chType}, callback)
			n.Solicitor().Solicit(ask(n, chInstA, mdns.DNSTypeTXT))
			stop()
		})
		loop(func(int) {
			svc := discovery.NewService(n, fmt.Sprintf("%016X.%s", 1, chType))
			settle := svc.Status().Connecting()
			stream := svc.AddressChanges(ctx)
			select {
			case <-stream:
			case <-ctx.Done():
			}
			settle(false, nil)
			svc.Close()
		})
		bounded := func(fn func(ctx context.Context) error) {
			loop(func(int) {
				c, stop := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { defer close(done); wantClosed(fn(c)) }()
				n.Has(chInstB)
				stop()
				<-done
			})
		}
		bounded(func(c context.Context) error {
			return n.Solicitor().Discover(c, discovery.Discovery{Solicitation: ask(n, chInstA, mdns.DNSTypeSRV)})
		})
		bounded(func(c context.Context) error {
			_, err := scanner.FindCommissionable(c, discovery.AnyCommissionable(), nil)
			return err
		})
		bounded(func(c context.Context) error { _, err := n.Browse(c, chType); return err })
		bounded(func(c context.Context) error { _, err := n.ResolveOperational(c, chCFID, chNode); return err })
		for range 50 * (1 + round%3) {
			n.Has(chInstA)
			n.Solicitor().Solicit(ask(n, chInstB, mdns.DNSTypeSRV))
		}
		if round%2 == 0 {
			scanner.Close()
		}
		if err := n.Close(); err != nil {
			t.Error(err)
		}
		closed.Store(true)
		if p := clk.Pending(); p != 0 {
			t.Errorf("%d timers armed after Close", p)
		}
		cancel()
		wg.Wait()
	}
}
