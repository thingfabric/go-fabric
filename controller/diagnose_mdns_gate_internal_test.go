// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Apache-2.0.

package controller

import (
	"context"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/diag"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// queueConn is an mdns.QueryConn that sends nothing and delivers what a
// test queues.
type queueConn struct{ out chan mdns.QueryResponse }

func (q *queueConn) Send([]byte) error                    { return nil }
func (q *queueConn) Responses() <-chan mdns.QueryResponse { return q.out }
func (q *queueConn) Close() error                         { return nil }

// TestDiagnoseMDNSHoldsNoGateAcrossTheCache (review II, R2-P2-dr-ctl-01):
// DiagnoseMDNS holds the closed gate across no wait. An observer of a
// discovery event is busy, on the goroutine that delivers the DNS-SD
// cache's callbacks, and then reads DiagnosticEvents, as OnDiagnosticEvent
// allows. DiagnoseMDNS returns meanwhile, and a Close that waits for the
// observer leaves the gate open to it, so all three return.
func TestDiagnoseMDNSHoldsNoGateAcrossTheCache(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn := &queueConn{out: make(chan mdns.QueryResponse, 4)}
	// The compressed fabric id of connectedhomeip's
	// src/crypto/tests/TestChipCryptoPAL.cpp:2644 at 043d5633.
	cfid := [8]byte{0x87, 0xE1, 0xB0, 0x04, 0xE2, 0x35, 0xA1, 0x30}
	c := &Controller{
		diagRing: diagevent.NewRing(diag.DefaultDiagnosticsCapacity),
		metrics:  newFakeMetrics(),
		names:    discovery.NewNames(conn, slog.New(slog.DiscardHandler)),
		fabric:   &commissioner.Fabric{Fabric: handshake.Fabric{Identity: &sigma.Identity{CompressedFabricID: cfid}}},
		stop:     func() {},
	}
	c.registry.Store(&client.Registry{})
	c.stopDiscover = c.watchDiscovery()

	entered, release, observed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.OnDiagnosticEvent(func(_ context.Context, e diagevent.Event) {
		if e.Kind != diagevent.KindDiscovery {
			return
		}
		once.Do(func() {
			close(entered)
			<-release
			_ = c.DiagnosticEvents()
			close(observed)
		})
	})

	// An operational record of the fabric's node 1, which the watch records.
	host := "0011223344556677.local."
	instance := "87E1B004E235A130-0000000000000001._matter._tcp.local."
	m := new(dns.Msg)
	m.Response = true
	m.Answer = []dns.RR{
		&dns.SRV{Hdr: dns.RR_Header{Name: instance, Rrtype: dns.TypeSRV, Class: dns.ClassINET | 0x8000, Ttl: 120}, Target: host, Port: 5540},
		&dns.AAAA{Hdr: dns.RR_Header{Name: host, Rrtype: dns.TypeAAAA, Class: dns.ClassINET | 0x8000, Ttl: 120}, AAAA: net.ParseIP("fe80::1")},
	}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	conn.out <- mdns.QueryResponse{Msg: b, IfIndex: 1}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the discovery event did not reach the observer")
	}

	diagnosed := make(chan struct{})
	go func() {
		defer close(diagnosed)
		_ = c.DiagnoseMDNS()
	}()
	select {
	case <-diagnosed:
	case <-ctx.Done():
		t.Fatal("DiagnoseMDNS waits for the observer")
	}

	// Close, until it waits for the gate's write lock or holds it.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = c.Close(ctx)
	}()
	for c.closeMu.TryRLock() { // false: a writer waits for or holds the gate
		began := c.closed
		c.closeMu.RUnlock()
		if began {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("Close never reached the gate")
		}
		runtime.Gosched()
	}

	close(release)
	for what, done := range map[string]chan struct{}{"Close": closed, "the observer": observed} {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("%s did not return: the closed gate deadlocked", what)
		}
	}
}
