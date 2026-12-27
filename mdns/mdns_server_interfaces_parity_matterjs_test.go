// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

// The interface cases of the describe "Host name" of matter.js
// packages/protocol/test/mdns/MdnsServerTest.ts at 2fc8945be
// (:3238-3942), ported by meaning on a three-interface fake wire: lo (1,
// 127.0.0.1), eth0 (2, 10.0.0.2) and docker0 (3, 172.17.0.1), as the
// describe's beforeEach has them (interfaces, MdnsServerTest.ts:3371-3375).
// The service is a published operational Service, so its address records
// follow each interface's addresses, as in matter.js's test
// (ARecord per ipV4 address, MdnsServerTest.ts:3352-3355). An interface the
// fake wire no longer lists has no addresses: the responder reads addresses on
// every record rebuild and keeps no last details
// (BD-Matter-MdnsFollowsAdvertisedAddresses).

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"
)

var hostLinks = map[int][]string{1: {"127.0.0.1"}, 2: {"10.0.0.2"}, 3: {"172.17.0.1"}}

// newHostFixture publishes the operational service on the three
// interfaces, ends its broadcast run after the first announcement and
// lets a second pass; it returns the service's key.
func newHostFixture(t *testing.T) (*Responder, *fakeWire, *fakeClock, Service) {
	t.Helper()
	r, w, clk := newWiredResponder(hostLinks)
	svc := operationalFixture(port1)
	if err := r.Publish(context.Background(), svc, EventStartup); err != nil {
		t.Fatal(err)
	}
	r.ServiceConnected(svc.InstanceName, svc.ServiceType)
	clk.Advance(time.Second)
	w.take()
	t.Cleanup(func() { _ = r.Close() })
	return r, w, clk, svc
}

// goodbyeInterfaces is the test's goodbyeInterfaces (MdnsServerTest.ts:3559-3565): the
// interface of every SRV goodbye.
func goodbyeInterfaces(ps []sentPacket) []int {
	var out []int
	for _, p := range ps {
		for _, rr := range p.msg.Answer {
			if rr.Header().Rrtype == dns.TypeSRV && rr.Header().Ttl == 0 {
				out = append(out, p.ifIndex)
			}
		}
	}
	return out
}

// aOn renders the A records sent on ifIndex as "value ttl=N".
func aOn(ps []sentPacket, ifIndex int) []string {
	var out []string
	for _, p := range ps {
		if p.ifIndex != ifIndex {
			continue
		}
		for _, rr := range p.msg.Answer {
			if a, ok := rr.(*dns.A); ok {
				out = append(out, a.A.String()+" ttl="+strconv.FormatUint(uint64(rr.Header().Ttl), 10))
			}
		}
	}
	return out
}

func TestMdnsServerHostNameInterfaces(t *testing.T) {
	t.Parallel()
	withdraw := func(t *testing.T, r *Responder, svc Service) {
		t.Helper()
		if err := r.Withdraw(context.Background(), svc.InstanceName, svc.ServiceType); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("says goodbye on an interface whose details can no longer be read", func(t *testing.T) {
		t.Parallel()
		r, w, _, svc := newHostFixture(t)
		w.setAddrs(2)
		withdraw(t, r, svc)
		if got := goodbyeInterfaces(w.take()); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("goodbyes on %v, want [1 2 3]", got)
		}
	})
	t.Run("keeps the goodbye of an interface that one listing misses", func(t *testing.T) {
		t.Parallel()
		r, w, _, svc := newHostFixture(t)
		key := noopKey(svc.InstanceName, svc.ServiceType)
		w.setAddrs(2)
		broadcastKey(r, key)
		w.setAddrs(2, "10.0.0.2")
		w.take()
		withdraw(t, r, svc)
		if got := goodbyeInterfaces(w.take()); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("goodbyes on %v, want [1 2 3]", got)
		}
	})
	t.Run("logs a failed goodbye on an interface that is no longer listed at debug level", func(t *testing.T) {
		t.Parallel()
		r, w, _, svc := newHostFixture(t)
		key := noopKey(svc.InstanceName, svc.ServiceType)
		w.setAddrs(2)
		broadcastKey(r, key)
		// The send fails on eth0 only: its goodbye is the one naming
		// eth0's address.
		w.setFail(func(m *dns.Msg) Reach {
			if slices.ContainsFunc(m.Answer, func(rr dns.RR) bool {
				a, ok := rr.(*dns.A)
				return ok && a.A.String() == "10.0.0.2"
			}) {
				return ReachFailed
			}
			return ReachAll
		})
		w.take()
		logs := withLogs(r)
		withdraw(t, r, svc)
		if got := goodbyeInterfaces(w.take()); !slices.Equal(got, []int{1, 3}) {
			t.Fatalf("goodbyes on %v, want [1 3]", got)
		}
		if n := len(warnings(logs)); n != 0 {
			t.Fatalf("%d log lines above debug, want 0", n)
		}
		// One line, as matter.js's levels are [DEBUG] (MdnsServerTest.ts:3592-3608).
		if got := logs.at(slog.LevelDebug); !slices.Equal(got, []string{"mdns.responder.multicast_not_sent"}) {
			t.Fatalf("debug lines %v, want the failed multicast only", got)
		}
	})
	t.Run("announces changed addresses on the broadcast after a refresh and says goodbye to the old ones", func(t *testing.T) {
		t.Parallel()
		r, w, _, svc := newHostFixture(t)
		w.setAddrs(2, "10.0.0.3")
		refresh(r)
		broadcastKey(r, noopKey(svc.InstanceName, svc.ServiceType))
		expectStrings(t, "A records on eth0", aOn(w.take(), 2), []string{"10.0.0.2 ttl=0", "10.0.0.3 ttl=120"})
	})
	t.Run("sends no goodbye once every record it sent has expired", func(t *testing.T) {
		t.Parallel()
		r, w, clk, svc := newHostFixture(t)
		clk.Advance(16 * time.Minute)
		w.take()
		withdraw(t, r, svc)
		expectSent(t, w.take(), 0)
	})
	t.Run("reads the interface addresses again after 15 minutes", func(t *testing.T) {
		t.Parallel()
		r, w, clk, svc := newHostFixture(t)
		key := noopKey(svc.InstanceName, svc.ServiceType)
		// matter.js's fixture does not follow interface changes
		// (checkInterfaces, MdnsServerTest.ts:3260-3263); neither does this one.
		r.watch.Stop()
		w.setAddrs(2, "10.0.0.3")
		clk.Advance(14 * time.Minute)
		w.take()
		broadcastKey(r, key)
		before := aOn(w.take(), 2)
		clk.Advance(2 * time.Minute)
		w.take()
		broadcastKey(r, key)
		after := aOn(w.take(), 2)
		expectStrings(t, "after 14 minutes", before, []string{"10.0.0.2 ttl=120"})
		if !slices.Contains(after, "10.0.0.3 ttl=120") || slices.Contains(after, "10.0.0.2 ttl=120") {
			t.Fatalf("after 16 minutes %v, want 10.0.0.3", after)
		}
	})
	t.Run("reads the details of a new interface once for two queries that arrive together", func(t *testing.T) {
		t.Parallel()
		r, w, _ := newWiredResponder(hostLinks)
		setRecords(r, "foo", srvRec(dummyQName, 1234, "abcd.local."), addrRR("abcd.local.", "10.0.0.2"))
		w.setAddrs(4, "10.0.1.2")
		w.mu.Lock()
		w.linkReads = 0
		w.mu.Unlock()
		reads := func() int {
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.linkReads
		}
		deliver(t, r, queryMsg([]dns.Question{question(dummyQName, dns.TypeSRV, false)}), 4, clientSource)
		first := reads()
		deliver(t, r, queryMsg([]dns.Question{question("AABBCCDDEE010000.local.", dns.TypeA, false)}), 4, clientSource)
		if n := reads(); n != first {
			t.Fatalf("the second query read the interface again: %d reads, %d after the first", n, first)
		}
		got := w.take()
		types := make([][]string, 0, len(got))
		for _, p := range got {
			var ts []string
			for _, rr := range p.msg.Answer {
				ts = append(ts, dns.TypeToString[rr.Header().Rrtype])
			}
			types = append(types, ts)
		}
		if len(types) != 1 || !slices.Equal(types[0], []string{"SRV"}) {
			t.Fatalf("answers %v, want [[SRV]]", types)
		}
	})
}

// The second and third case of MdnsServerTest.ts:3440-3502, which announce a
// service whose records take the place of withdrawn ones; in the third nothing
// is replaced. The first ("announces another service in a withdrawal after the
// host name changed", MdnsServerTest.ts:3454-3465) is not ported: there the host
// name moves with a MAC, here it stays the Service's
// (BD-Matter-MdnsFollowsAdvertisedAddresses).
func TestMdnsServerHostNameReplacingAnnouncements(t *testing.T) {
	t.Parallel()
	const bar = "bar.b.c.d."
	barAnnouncedOn := func(ps []sentPacket) []int {
		var out []int
		for _, p := range ps {
			if slices.ContainsFunc(p.msg.Answer, func(rr dns.RR) bool { return rr.Header().Name == bar && rr.Header().Ttl > 0 }) {
				out = append(out, p.ifIndex)
			}
		}
		return out
	}
	t.Run("announces another service only on listed interfaces", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newWiredResponder(hostLinks)
		ip := "10.9.9.1"
		setGen(r, "bar", func() []dns.RR { return []dns.RR{srvRec(bar, 1235, gbHost), flushed(addrRR(gbHost, ip))} })
		setGen(r, "foo", func() []dns.RR { return []dns.RR{srvRec(dummyQName, 1234, gbHost), flushed(addrRR(gbHost, ip))} })
		broadcastKey(r)
		clk.Advance(time.Second)
		w.take()
		w.setAddrs(2)
		ip = "10.9.9.2"
		withdrawKey(r, "foo")
		got := w.take()
		if on := barAnnouncedOn(got); !slices.Equal(on, []int{1, 3}) {
			t.Fatalf("bar announced on %v, want [1 3]", on)
		}
		if !slices.Contains(goodbyeInterfaces(got), 2) {
			t.Fatalf("no goodbye on the unlisted interface: %v", goodbyeInterfaces(got))
		}
	})
	t.Run("announces no other service in a withdrawal that replaces nothing", func(t *testing.T) {
		t.Parallel()
		r, w, clk := newWiredResponder(map[int][]string{1: {dummyIP}})
		setGen(r, "bar", func() []dns.RR {
			return []dns.RR{ptrRR("_srv._tcp.local.", bar), srvRec(bar, 1235, gbHost), addrRR(gbHost, dummyIP)}
		})
		setGen(r, "foo", func() []dns.RR {
			return []dns.RR{ptrRR("_srv._tcp.local.", dummyQName), srvRec(dummyQName, 1234, gbHost), addrRR(gbHost, dummyIP)}
		})
		broadcastKey(r)
		clk.Advance(time.Second)
		w.take()
		withdrawKey(r, "foo")
		got := w.take()
		if len(got) == 0 {
			t.Fatal("nothing sent for the withdrawal")
		}
		if on := barAnnouncedOn(got); len(on) != 0 {
			t.Fatalf("bar announced on %v, want nowhere", on)
		}
	})
}
