// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// unicastTo counts the packets sent by unicast to ip.
func unicastTo(w *fakeWire, ip net.IP) int {
	n := 0
	for _, p := range w.take() {
		if p.dst != nil && p.dst.IP.Equal(ip) {
			n++
		}
	}
	return n
}

// TestUnicastAnswersToOneSourceAreBounded: per service a source gets two
// unicast answers to its QU queries within a second, however many it sends: the
// one matter.js's rule sends in place of a multicast, and one copy beside a
// multicast. So the responder cannot be used to reflect queries at a spoofed
// source. After the second it answers by unicast again.
func TestUnicastAnswersToOneSourceAreBounded(t *testing.T) {
	t.Parallel()
	r, w, clk := newServerFixture()
	// One ordinary multicast answer primes the peers' caches.
	deliver(t, r, queryMsg([]dns.Question{question(dummyQName, dns.TypeANY, false)}), 1, dummySource)
	_ = w.take()

	q := queryMsg([]dns.Question{question(dummyQName, dns.TypeANY, true)})
	const queries = 100
	for range queries {
		deliver(t, r, q, 1, dummySource)
	}
	if n := unicastTo(w, dummySource.IP); n != 2 {
		t.Fatalf("%d unicast answers to one source within one instant for %d queries, want 2", n, queries)
	}
	// Another source is answered on its own budget.
	other := &net.UDPAddr{IP: net.ParseIP("1.2.3.5"), Port: 5353}
	deliver(t, r, q, 1, other)
	if n := unicastTo(w, other.IP); n != 1 {
		t.Fatalf("%d unicast answers to a second source, want 1", n)
	}
	clk.Advance(time.Second)
	_ = w.take()
	deliver(t, r, q, 1, dummySource)
	if n := unicastTo(w, dummySource.IP); n != 1 {
		t.Errorf("%d unicast answers to the first source a second later, want 1", n)
	}
}

// TestUnicastBudgetCountsSources: the bound is on sources, whatever the number
// of services each is answered with; a source it has room for keeps its own
// budget per service, and the expired ones make room.
func TestUnicastBudgetCountsSources(t *testing.T) {
	t.Parallel()
	b, now := unicastBudget{}, time.Unix(1000, 0)
	source := func(i int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(10, 0, 0, byte(i)), Port: 5353} }
	for i := range maxUnicastSources {
		for _, service := range []string{"a", "b", "c"} {
			if !b.allow(1, source(i), service, now) {
				t.Fatalf("source %d, service %s refused", i, service)
			}
			if b.allow(1, source(i), service, now) {
				t.Fatalf("source %d, service %s allowed twice", i, service)
			}
		}
	}
	if b.allow(1, source(maxUnicastSources), "a", now) || b.allow(2, source(0), "a", now) {
		t.Error("a source beyond the bound was allowed")
	}
	if !b.allow(1, source(0), "d", now) {
		t.Error("a source in the full table was refused another service")
	}
	if !b.allow(1, source(maxUnicastSources), "a", now.Add(unicastInterval)) {
		t.Error("no room after the interval")
	}
	if len(b) != 1 {
		t.Errorf("%d sources remembered after the interval, want 1", len(b))
	}
}
