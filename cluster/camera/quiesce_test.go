// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/camera"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
)

var _ contract.Lifecycle = (*camera.PushTransport)(nil)

// TestPushTransportQuiesceStopsTheExpiry holds the contract of
// contract.Lifecycle for the PushTransport: after MatterClose no
// expiry timer is armed, and the connection's expiry neither reaches the
// port nor changes CurrentConnections. A reassembly that puts the same
// server back (SetEndpoint) arms the expiry again for the time left to its
// deadline, as EvseServer re-arms its own; one that passed while the
// server was out fires at once. Before, the package had no
// MatterClose and the timer deallocated through the port after the
// server was gone.
func TestPushTransportQuiesceStopsTheExpiry(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_000_000, 0))
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
	o := motionOptions()
	expiry := uint32(30)
	o.ExpiryTime = &expiry
	allocatePush(t, p, o)
	clk.Advance(10 * time.Second)

	_ = p.MatterClose(context.Background())
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed after MatterClose", n)
	}
	clk.Advance(5 * time.Second)
	if len(m.deallocated) != 0 || len(p.Connections()) != 1 {
		t.Fatalf("after MatterClose: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
	}

	// Put back: the deadline stands, 15 s are left.
	p.SetEndpoint(1)
	clk.Advance(14 * time.Second)
	if len(m.deallocated) != 0 {
		t.Fatal("expired before the time left")
	}
	clk.Advance(time.Second)
	if len(m.deallocated) != 1 || len(p.Connections()) != 0 {
		t.Fatalf("after the remount: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
	}
}

// TestPushTransportRemountAfterTheDeadlineExpiresAtOnce: an expiry whose
// deadline passed while the server was quiesced deallocates at the remount.
func TestPushTransportRemountAfterTheDeadlineExpiresAtOnce(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_000_000, 0))
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
	o := motionOptions()
	expiry := uint32(30)
	o.ExpiryTime = &expiry
	allocatePush(t, p, o)
	_ = p.MatterClose(context.Background())
	clk.Advance(time.Minute)
	if len(m.deallocated) != 0 {
		t.Fatal("expired while quiesced")
	}
	p.SetEndpoint(1)
	clk.Advance(0)
	if len(m.deallocated) != 1 || len(p.Connections()) != 0 {
		t.Fatalf("after the remount: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
	}
}

// TestRestoredTransportExpires: a transport allocated for a time is
// deallocated after a restart too, the whole time after it, whether the host
// hands the connections to the constructor or a store's values are restored
// before or after the server has its endpoint.
func TestRestoredTransportExpires(t *testing.T) {
	t.Parallel()
	first, _ := newPush(t)
	o := motionOptions()
	o.ExpiryTime = new(uint32(30))
	allocatePush(t, first, o)
	kept := first.Connections()
	restore := func(t *testing.T, p *camera.PushTransport) {
		t.Helper()
		if err := p.RestoreAttributes(context.Background(), specbase.Values{padef.AttrCurrentConnections: kept}); err != nil {
			t.Fatal(err)
		}
	}
	for name, start := range map[string]func(*testing.T, *clocktest.Fake) (*camera.PushTransport, *mockPush){
		"constructed": func(t *testing.T, clk *clocktest.Fake) (*camera.PushTransport, *mockPush) {
			t.Helper()
			p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock, c.Connections = clk, kept })
			p.SetEndpoint(1)
			return p, m
		},
		"restored before the endpoint": func(t *testing.T, clk *clocktest.Fake) (*camera.PushTransport, *mockPush) {
			t.Helper()
			p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
			restore(t, p)
			p.SetEndpoint(1)
			return p, m
		},
		"restored after the endpoint": func(t *testing.T, clk *clocktest.Fake) (*camera.PushTransport, *mockPush) {
			t.Helper()
			p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
			p.SetEndpoint(1)
			restore(t, p)
			return p, m
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Unix(1_000_000, 0))
			p, m := start(t, clk)
			clk.Advance(29 * time.Second)
			if len(m.deallocated) != 0 || len(p.Connections()) != 1 {
				t.Fatalf("before the time: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
			}
			clk.Advance(time.Second)
			if len(m.deallocated) != 1 || len(p.Connections()) != 0 {
				t.Fatalf("after the time: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
			}
		})
	}
}

// TestPushAllocateAfterQuiesceArmsNoTimer: an allocation in flight across
// MatterClose — here one that commits after it — keeps its expiry
// deadline but arms no timer; SetEndpoint arms it for the time left.
// Before, commitAllocation armed the expiry on the quiesced server.
func TestPushAllocateAfterQuiesceArmsNoTimer(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_000_000, 0))
	p, m := newPush(t, func(c *camera.PushTransportConfig) { c.Clock = clk })
	_ = p.MatterClose(context.Background())
	o := motionOptions()
	expiry := uint32(30)
	o.ExpiryTime = &expiry
	allocatePush(t, p, o)
	if n := clk.Pending(); n != 0 {
		t.Fatalf("%d timers armed on the quiesced server", n)
	}
	clk.Advance(10 * time.Second)
	p.SetEndpoint(1)
	clk.Advance(19 * time.Second)
	if len(m.deallocated) != 0 {
		t.Fatal("expired before the time left")
	}
	clk.Advance(time.Second)
	if len(m.deallocated) != 1 || len(p.Connections()) != 0 {
		t.Fatalf("after the remount: deallocated %v, connections %d", m.deallocated, len(p.Connections()))
	}
}
