// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package mdns

// The one-second hold of a multicast record, ported by meaning from
// matter.js packages/protocol/test/mdns/MdnsServerTest.ts at 2fc8945be. The cases:
// "server answers the same ANY query within a second once the second has
// passed" (:644-710) and the describe "Last multicast answer (RFC 6762
// §5.4 and §6, as CHIP counts it)" (:1227-1340), on the fake wire and the
// fake clock.

import (
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// stampedPacket is a sent packet with the fake clock's time it was taken.
type stampedPacket struct {
	sentPacket
	at time.Time
}

// stampWire collects what the responder sends with the time it left —
// matter.js's `responses.push({..., at: Time.nowMs})`.
type stampWire struct {
	w    *fakeWire
	clk  *fakeClock
	sent []stampedPacket
}

func (s *stampWire) collect() {
	for _, p := range s.w.take() {
		s.sent = append(s.sent, stampedPacket{sentPacket: p, at: s.clk.Now()})
	}
}

// waitFor is the test's waitFor: d passes in 5 ms steps while the sends
// of each step are collected (MdnsServerTest.ts:85-87).
func (s *stampWire) waitFor(d time.Duration) {
	s.collect()
	for d > 0 {
		step := min(d, 5*time.Millisecond)
		s.clk.Advance(step)
		s.collect()
		d -= step
	}
}

// multicastSince is the test's multicastSince (MdnsServerTest.ts:1256-1263): the multicast
// packets taken at or after since that answer a record of rrtype with a
// positive TTL.
func (s *stampWire) multicastSince(since time.Time, rrtype uint16) []stampedPacket {
	var out []stampedPacket
	for _, p := range s.sent {
		if p.dst != nil || p.at.Before(since) {
			continue
		}
		for _, rr := range p.msg.Answer {
			if rr.Header().Rrtype == rrtype && rr.Header().Ttl > 0 {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// clientSource is CLIENT_IPv4 (MdnsServerTest.ts:43).
var clientSource = &net.UDPAddr{IP: net.ParseIP("192.168.200.2"), Port: 5353}

func TestMdnsServerSameAnyQueryOnceTheSecondPassed(t *testing.T) {
	t.Parallel()
	t.Run("server answers the same ANY query within a second once the second has passed", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newServerFixture()
		s := &stampWire{w: w, clk: clk}
		deliver(t, r, anyQuery(), 1, dummySource)
		s.waitFor(time.Millisecond)
		expectSent(t, packetsOf(s.sent), 1)
		first := s.sent[0]
		expectResponse(t, first.sentPacket, 1, nil, []dns.RR{fooPTR(), fooSRV(), fooTXT()}, []dns.RR{fooA()})
		s.sent = nil
		clk.Advance(500 * time.Millisecond)
		deliver(t, r, anyQuery(), 1, dummySource)
		s.waitFor(400 * time.Millisecond)
		expectSent(t, packetsOf(s.sent), 0)
		s.waitFor(200 * time.Millisecond)
		expectSent(t, packetsOf(s.sent), 1)
		expectResponse(t, s.sent[0].sentPacket, 1, nil, []dns.RR{fooPTR(), fooSRV(), fooTXT()}, []dns.RR{fooA()})
	})
}

func packetsOf(ps []stampedPacket) []sentPacket {
	out := make([]sentPacket, len(ps))
	for i, p := range ps {
		out[i] = p.sentPacket
	}
	return out
}

func TestMdnsServerLastMulticastAnswer(t *testing.T) {
	t.Parallel()
	fixture := func() (*Responder, *stampWire, *fakeClock) {
		r, w, clk := newServerFixture()
		return r, &stampWire{w: w, clk: clk}, clk
	}
	// query is the describe's query (MdnsServerTest.ts:1240-1254): one question per type,
	// A for the host name, from the client.
	query := func(t *testing.T, r *Responder, qu bool, types ...uint16) {
		t.Helper()
		qs := make([]dns.Question, 0, len(types))
		for _, ty := range types {
			name := dummyQName
			if ty == dns.TypeA {
				name = "abcd.local."
			}
			qs = append(qs, question(name, ty, qu))
		}
		deliver(t, r, queryMsg(qs), 1, clientSource)
	}

	t.Run("answers a QU query by multicast right after an announcement", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		broadcastKey(r)
		s.waitFor(300 * time.Millisecond)
		queriedAt := clk.Now()
		query(t, r, true, dns.TypePTR)
		s.waitFor(150 * time.Millisecond)
		if n := len(s.multicastSince(queriedAt, dns.TypePTR)); n != 1 {
			t.Fatalf("%d multicast PTR answers since the query, want 1", n)
		}
		// Not matter.js's: the client gets a direct copy too
		// (BD-Matter-MdnsQUAnsweredToSender).
		if _, direct := splitSent(packetsOf(s.sent)); len(direct) != 1 {
			t.Fatalf("%d direct answers, want 1", len(direct))
		}
	})
	t.Run("answers a QM query at once after an announcement and after an answer that carried it as additional", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		broadcastKey(r)
		s.waitFor(300 * time.Millisecond)
		query(t, r, false, dns.TypePTR)
		s.waitFor(150 * time.Millisecond)
		queriedAt := clk.Now()
		query(t, r, false, dns.TypeSRV, dns.TypeTXT, dns.TypeA)
		s.waitFor(150 * time.Millisecond)
		if n := len(s.multicastSince(queriedAt, dns.TypeSRV)); n != 1 {
			t.Fatalf("%d multicast SRV answers since the query, want 1", n)
		}
	})
	t.Run("answers a lookup started 1.4 s after an announcement before a withdrawal 0.4 s later", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		broadcastKey(r)
		s.waitFor(330 * time.Millisecond)
		query(t, r, true, dns.TypePTR)
		s.waitFor(1000 * time.Millisecond)
		query(t, r, false, dns.TypePTR)
		s.waitFor(60 * time.Millisecond)
		lookupAt := clk.Now()
		query(t, r, true, dns.TypeSRV, dns.TypeTXT, dns.TypeA)
		query(t, r, false, dns.TypeSRV, dns.TypeTXT, dns.TypeA)
		s.waitFor(370 * time.Millisecond)
		withdrawKey(r, "foo")
		s.collect()
		if n := len(s.multicastSince(lookupAt, dns.TypeSRV)); n == 0 {
			t.Fatal("no multicast SRV answer since the lookup")
		}
	})
	t.Run("announces at once right after a multicast answer", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		query(t, r, false, dns.TypeSRV)
		s.waitFor(150 * time.Millisecond)
		announcedAt := clk.Now()
		broadcastKey(r)
		s.waitFor(10 * time.Millisecond)
		if n := len(s.multicastSince(announcedAt, dns.TypeSRV)); n != 1 {
			t.Fatalf("%d multicast SRV packets since the broadcast, want 1", n)
		}
	})
	t.Run("counts a deferred additional record sent alone as an answer", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		query(t, r, false, dns.TypeA)
		s.waitFor(300 * time.Millisecond)
		query(t, r, false, dns.TypeSRV)
		s.waitFor(1150 * time.Millisecond)
		repeatedAt := clk.Now()
		query(t, r, false, dns.TypeA)
		s.waitFor(500 * time.Millisecond)
		if n := len(s.multicastSince(repeatedAt.Add(-500*time.Millisecond), dns.TypeA)); n != 1 {
			t.Fatalf("%d multicast A answers around the repeat, want 1", n)
		}
	})
	t.Run("still holds back a record answered by multicast less than a second ago", func(t *testing.T) {
		t.Parallel()
		r, s, clk := fixture()
		query(t, r, false, dns.TypeSRV)
		s.waitFor(150 * time.Millisecond)
		repeatedAt := clk.Now()
		query(t, r, false, dns.TypeSRV)
		s.waitFor(500 * time.Millisecond)
		if n := len(s.multicastSince(repeatedAt, dns.TypeSRV)); n != 0 {
			t.Fatalf("%d multicast SRV answers since the repeat, want 0", n)
		}
	})
}
