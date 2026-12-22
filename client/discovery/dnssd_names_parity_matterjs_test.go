// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

// Cases of matter.js packages/general/test/net/dns-sd/DnssdNamesTest.ts at
// effbe2151, ported by meaning against Names (the cache), its ingress
// filters and its Solicitor, on the fake connection and the fake clock of
// helpers_test.go. Each test names the it case it ports.
//
// matter.js's DnssdNames has no filter of its own (DnssdNames.ts:216
// filters only when #filters.size > 0); this module's cache installs the
// service admit-list as its first filter (names.go newNames), so the
// filter cases start from an empty filter set (setFilters).

const instQ2 = "BBBBBBBBBBBBBBBB._matterc._udp.local"

// svcQ is the service-type name a PTR record is published under.
const svcQ = "_matterc._udp.local"

// setFilters replaces the cache's ingress filters with accept, in order,
// and returns the installed handles.
func setFilters(t *testing.T, n *Names, accept ...func(*Record) bool) []*ingressFilter {
	t.Helper()
	var out []*ingressFilter
	inTurn(t, n, func() {
		n.filters = nil
		for _, a := range accept {
			out = append(out, n.addFilter(a))
		}
	})
	return out
}

func rejectAll(*Record) bool { return false }

func nameIs(qname string) func(*Record) bool {
	return func(r *Record) bool { return r.Name == qname }
}

func srvPorts(n *Names, qname string) []uint16 {
	var out []uint16
	recs := n.Get(qname).Records()
	for i := range recs {
		if recs[i].Type == mdns.DNSTypeSRV {
			out = append(out, recs[i].SRV.Port)
		}
	}
	return out
}

// wantParams holds p to exactly want, the keys in the spelling stored.
func wantParams(t *testing.T, p Parameters, want map[string]string) {
	t.Helper()
	if len(p) != len(want) {
		t.Fatalf("parameters = %q, want %q", p, want)
	}
	for k, v := range want {
		got, ok := p[k]
		if !ok || string(got) != v {
			t.Fatalf("parameters = %q, want %q", p, want)
		}
	}
}

// "discovers": a broadcast of SRV and TXT for the instance and A and AAAA
// for its host makes both names discovered, with the records as sent;
// the AAAA keeps its interface, the A none.
func TestDnssdNamesDiscoversParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	var discovered []string
	inTurn(t, n, func() { n.onDiscovered(func(nm *Name) { discovered = append(discovered, nm.QName()) }) })
	at := clk.Now()
	deliver(t, n, 7,
		[]dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), txtRR(instQ, 3600, false, "foo=bar", "flag")},
		aRR(hostQ, "192.0.2.1", 3600, false), aaaaRR(hostQ, "fd00::1", 3600, false),
	)
	slices.Sort(discovered)
	if want := []string{instQ, hostQ}; !slices.Equal(discovered, want) {
		t.Fatalf("discovered = %v, want %v", discovered, want)
	}
	if !n.Has(instQ) || !n.Has(hostQ) {
		t.Fatal("instance and host must be cached")
	}
	expires := at.Add(time.Duration(3600*DefaultTTLGraceFactor*1000) * time.Millisecond)
	inst := n.Get(instQ).Records()
	if len(inst) != 2 {
		t.Fatalf("instance records = %+v, want SRV and TXT", inst)
	}
	for _, r := range inst {
		if r.TTL != time.Hour || !r.InstalledAt.Equal(at) || !r.ExpiresAt.Equal(expires) {
			t.Fatalf("record %+v: want TTL 1h, installed at %v, expiring at %v", r, at, expires)
		}
		switch r.Type {
		case mdns.DNSTypeSRV:
			if r.SRV.Target != hostQ || r.SRV.Port != 5540 {
				t.Fatalf("SRV = %+v", r.SRV)
			}
		case mdns.DNSTypeTXT:
			if len(r.TXT) != 2 || string(r.TXT[0]) != "foo=bar" || string(r.TXT[1]) != "flag" {
				t.Fatalf("TXT = %q", r.TXT)
			}
		default:
			t.Fatalf("unexpected instance record %+v", r)
		}
	}
	host := n.Get(hostQ).Records()
	if len(host) != 2 {
		t.Fatalf("host records = %+v, want A and AAAA", host)
	}
	for _, r := range host {
		switch r.Type {
		case mdns.DNSTypeA:
			if r.IP.String() != "192.0.2.1" || r.SourceIntf != "" {
				t.Fatalf("A = %+v", r)
			}
		case mdns.DNSTypeAAAA:
			if r.IP.String() != "fd00::1" || r.SourceIntf != "eth7" {
				t.Fatalf("AAAA = %+v", r)
			}
		default:
			t.Fatalf("unexpected host record %+v", r)
		}
	}
}

// "expires": records of one hour are held at 30 minutes and gone, with
// both names, at 1.5 hours.
func TestDnssdNamesExpiresParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false)}, aaaaRR(hostQ, "fd00::1", 3600, false))
	clk.advance(n, 30*time.Minute)
	if !n.Has(instQ) || !n.Has(hostQ) {
		t.Fatal("names gone before their TTL")
	}
	clk.advance(n, time.Hour)
	if n.Has(instQ) || n.Has(hostQ) {
		t.Fatal("names still cached after 1.5 h")
	}
}

// The filter cases (DnssdNamesTest.ts "filters"): a filter added at run
// time admits, a deleted one no longer does, any filter admits (OR), one
// deleted leaves the other, a deleted filter keeps what it admitted, and
// no filter at all admits everything.
func TestDnssdNamesFiltersParityMatterJS(t *testing.T) {
	t.Parallel()
	pkt := func(t *testing.T, n *Names, qname string) {
		t.Helper()
		deliver(t, n, 0, []dns.RR{srvRR(qname, hostQ, 5540, 3600, false)}, aaaaRR(hostQ, "fd00::1", 3600, false))
	}
	t.Run("accepts records matching a dynamically added filter", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		setFilters(t, n, rejectAll)
		inTurn(t, n, func() { n.addFilter(nameIs(instQ)) })
		pkt(t, n, instQ)
		if !n.Has(instQ) || !n.Has(hostQ) {
			t.Fatal("the filter added at run time did not admit the service")
		}
	})
	t.Run("stops accepting records after filter removal", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		f := setFilters(t, n, rejectAll, nameIs(instQ))
		inTurn(t, n, func() { n.deleteFilter(f[1]) })
		pkt(t, n, instQ)
		if n.Has(instQ) {
			t.Fatal("a deleted filter still admitted the service")
		}
	})
	t.Run("accepts records if any filter matches (OR semantics)", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		setFilters(t, n, rejectAll, nameIs(instQ), nameIs(instQ2))
		pkt(t, n, instQ)
		pkt(t, n, instQ2)
		if !n.Has(instQ) || !n.Has(instQ2) {
			t.Fatal("each service must be admitted by its own filter")
		}
	})
	t.Run("removing one filter keeps the other active", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		f := setFilters(t, n, rejectAll, nameIs(instQ), nameIs(instQ2))
		inTurn(t, n, func() { n.deleteFilter(f[1]) })
		pkt(t, n, instQ)
		pkt(t, n, instQ2)
		if n.Has(instQ) || !n.Has(instQ2) {
			t.Fatalf("has %s = %v, has %s = %v; want only the second", instQ, n.Has(instQ), instQ2, n.Has(instQ2))
		}
	})
	t.Run("already-discovered names persist after filter removal", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		f := setFilters(t, n, rejectAll, nameIs(instQ))
		pkt(t, n, instQ)
		inTurn(t, n, func() { n.deleteFilter(f[1]) })
		if !n.Has(instQ) {
			t.Fatal("deleting the filter dropped the name it admitted")
		}
		pkt(t, n, instQ2)
		if n.Has(instQ2) {
			t.Fatal("a service no remaining filter admits was cached")
		}
	})
	t.Run("no filters means accept all records", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		setFilters(t, n)
		pkt(t, n, "printer._ipp._tcp.local")
		pkt(t, n, instQ)
		if !n.Has("printer._ipp._tcp.local") || !n.Has(instQ) {
			t.Fatal("with no filter every service must be cached")
		}
	})
}

// "filters but tracks and expires SRV even if filtered out": two
// instances share a host; the filter admits the second only. The first
// stays out, the second and the shared host enter and expire with their
// TTL.
func TestDnssdNamesFilteredSRVExpiresParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	setFilters(t, n, nameIs(instQ2))
	deliver(t, n, 0,
		[]dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), srvRR(instQ2, hostQ, 5541, 3600, false)},
		aaaaRR(hostQ, "fd00::1", 3600, false),
	)
	if n.Has(instQ) || !n.Has(instQ2) || !n.Has(hostQ) {
		t.Fatalf("has inst1 %v inst2 %v host %v; want inst2 and host", n.Has(instQ), n.Has(instQ2), n.Has(hostQ))
	}
	clk.advance(n, 2*time.Hour)
	if n.Has(instQ2) || n.Has(hostQ) {
		t.Fatal("the admitted service and its host must expire")
	}
}

// "exposes no address and no target host for a service that is
// unavailable": an SRV of port 0 is not installed, so the service has no
// address and the AAAA of its host enters neither the cache nor the stage.
func TestDnssdNamesUnavailableServiceHasNoAddressParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	setFilters(t, n, nameIs(instQ))
	s := NewService(n, instQ)
	t.Cleanup(s.Close)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 0, 3600, false), aaaaRR(hostQ, "fd00::99", 3600, false)})
	clk.advance(n, 10*time.Millisecond)
	if got := s.Addresses(); len(got) != 0 {
		t.Fatalf("addresses = %v, want none", got)
	}
	if n.Has(hostQ) {
		t.Fatal("the target host of an unavailable service was cached")
	}
}

// "does not stage IP records from a packet whose only relevant record is
// unavailable": a later valid SRV for the host finds no staged address.
func TestDnssdNamesUnavailableServiceStagesNothingParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	setFilters(t, n, nameIs(instQ))
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 0, 3600, false), aaaaRR(hostQ, "fd00::99", 3600, false)})
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false)})
	if got := n.Get(hostQ).Records(); len(got) != 0 {
		t.Fatalf("host records = %+v, want none staged", got)
	}
}

// "keeps a known service when a later announcement designates it
// unavailable".
func TestDnssdNamesKeepsServiceOnUnavailableAnnouncementParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 1234, 3600, false)}, aaaaRR(hostQ, "fd00::1", 3600, false))
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 0, 3600, false)})
	if got := srvPorts(n, instQ); !slices.Equal(got, []uint16{1234}) {
		t.Fatalf("SRV ports = %v, want [1234]", got)
	}
}

// The TXT parameter cases: a goodbye of the TXT empties the parameters, a
// replacement drops the keys it does not carry, binary values stay raw,
// and an empty value (key=) is kept.
func TestDnssdNamesTXTParametersParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("recomputes parameters when a TXT record is removed", func(t *testing.T) {
		t.Parallel()
		n, _, clk := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), txtRR(instQ, 3600, false, "a=1", "b=2")})
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"a": "1", "b": "2"})
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 0, false, "a=1", "b=2")})
		clk.advance(n, 2*time.Second)
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{})
		if !n.Has(instQ) {
			t.Fatal("the SRV keeps the name")
		}
	})
	t.Run("drops keys absent from a replacement TXT record", func(t *testing.T) {
		t.Parallel()
		n, _, clk := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), txtRR(instQ, 3600, false, "a=1", "b=2")})
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 0, false, "a=1", "b=2"), txtRR(instQ, 3600, false, "b=3")})
		clk.advance(n, 2*time.Second)
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"b": "3"})
	})
	t.Run("exposes binary TXT values via parameters.raw while preserving the string view for ASCII keys", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		bin := []byte{0x5a, 0xaf, 0x35, 0x9c, 0x05, 0x01, 0xa1, 0xb0}
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), txtRR(instQ, 3600, false, "SII=5000", "xa="+string(bin))})
		p := n.Get(instQ).Parameters()
		if raw, ok := p.Raw("xa"); !ok || !bytes.Equal(raw, bin) {
			t.Fatalf("raw xa = %x, %v; want %x", raw, ok, bin)
		}
		if v, ok := p.Get("SII"); !ok || v != "5000" {
			t.Fatalf("SII = %q, %v", v, ok)
		}
	})
	t.Run("preserves empty-value TXT entries (key=) per RFC 6763 §6.4", func(t *testing.T) {
		t.Parallel()
		n, _, _ := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false), txtRR(instQ, 3600, false, "yy=", "flag")})
		p := n.Get(instQ).Parameters()
		wantParams(t, p, map[string]string{"yy": "", "flag": ""})
		for _, k := range []string{"yy", "flag"} {
			if v, ok := p.Get(k); !ok || v != "" {
				t.Fatalf("%s = %q, %v; want present and empty", k, v, ok)
			}
		}
	})
}

// "keeps a record re-announced within the goodbye delay": a goodbye
// followed within the second by the record again keeps it.
func TestDnssdNamesReannouncedWithinGoodbyeDelayParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	announce := func(ttl uint32) {
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, ttl, false), txtRR(instQ, ttl, false, "a=1")})
	}
	announce(3600)
	clk.advance(n, time.Minute)
	announce(0)
	clk.advance(n, 100*time.Millisecond)
	if !n.Has(instQ) {
		t.Fatal("gone before the goodbye delay")
	}
	announce(3600)
	clk.advance(n, 1100*time.Millisecond)
	if !n.Has(instQ) || len(n.Get(instQ).Records()) != 2 {
		t.Fatal("the re-announced records must stay")
	}
}

// The cache-flush cases: a flushing TXT retires the one it supersedes,
// not an unchanged copy, nor the record a rejected replacement would have
// superseded, nor records of another type; between two TXT records the
// newer spelling of a key wins.
func TestDnssdNamesCacheFlushParityMatterJS(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*Names, *fakeClock) {
		t.Helper()
		n, _, clk := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 1234, 3600, true), txtRR(instQ, 3600, true, "a=1")})
		clk.advance(n, time.Minute)
		return n, clk
	}
	t.Run("retires the superseded TXT record", func(t *testing.T) {
		t.Parallel()
		n, clk := start(t)
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 3600, true, "b=2")})
		clk.advance(n, 1100*time.Millisecond)
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"b": "2"})
	})
	t.Run("keeps a record a responder re-announces unchanged", func(t *testing.T) {
		t.Parallel()
		n, clk := start(t)
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 3600, true, "a=1")})
		clk.advance(n, 1100*time.Millisecond)
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"a": "1"})
	})
	t.Run("lets the newer record's key win over an older one that differs only in case", func(t *testing.T) {
		t.Parallel()
		n, _, clk := testNames(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 1234, 3600, false), txtRR(instQ, 3600, false, "a=1")})
		clk.advance(n, time.Minute)
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 3600, false, "A=2")})
		clk.advance(n, 1100*time.Millisecond)
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"A": "2"})
	})
	t.Run("keeps the record a rejected replacement would have superseded", func(t *testing.T) {
		t.Parallel()
		n, clk := start(t)
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 0, 3600, true)})
		clk.advance(n, 1100*time.Millisecond)
		if got := srvPorts(n, instQ); !slices.Equal(got, []uint16{1234}) {
			t.Fatalf("SRV ports = %v, want [1234]", got)
		}
		// The control: an accepted replacement retires it.
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5541, 3600, true)})
		clk.advance(n, 1100*time.Millisecond)
		if got := srvPorts(n, instQ); !slices.Equal(got, []uint16{5541}) {
			t.Fatalf("SRV ports after an accepted flush = %v, want [5541]", got)
		}
	})
	t.Run("retires only the type the flushing record carries", func(t *testing.T) {
		t.Parallel()
		n, clk := start(t)
		deliver(t, n, 0, []dns.RR{txtRR(instQ, 3600, true, "b=2")})
		clk.advance(n, 1100*time.Millisecond)
		if got := srvPorts(n, instQ); !slices.Equal(got, []uint16{1234}) {
			t.Fatalf("SRV ports = %v, want the SRV kept", got)
		}
		wantParams(t, n.Get(instQ).Parameters(), map[string]string{"b": "2"})
	})
}

// "keeps a staged address set a responder had to split across packets":
// two flushing AAAA of a host no SRV names yet, 10 ms apart, are both
// kept on the stage and replayed when an SRV names the host.
func TestDnssdNamesStagedSplitAddressSetParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	setFilters(t, n, nameIs(svcQ), nameIs(instQ))
	for _, ip := range []string{"fe80::1", "fe80::2"} {
		deliver(t, n, 0, []dns.RR{ptrRR(svcQ, instQ, 3600), aaaaRR(hostQ, ip, 3600, true)})
		clk.advance(n, 10*time.Millisecond)
	}
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 3600, false)})
	recs := n.Get(hostQ).Records()
	ips := make([]string, 0, len(recs))
	for i := range recs {
		ips = append(ips, recs[i].IP.String())
	}
	slices.Sort(ips)
	if !slices.Equal(ips, []string{"fe80::1", "fe80::2"}) {
		t.Fatalf("host addresses = %v, want both halves of the set", ips)
	}
}

// "ignores the bit on a shared PTR record": a flushing PTR of one
// instance leaves the PTR of the other.
func TestDnssdNamesSharedPTRIgnoresFlushParityMatterJS(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	setFilters(t, n, nameIs(svcQ))
	deliver(t, n, 0, []dns.RR{ptrRR(svcQ, instQ, 3600), ptrRR(svcQ, instQ2, 3600)})
	if got := len(n.Get(svcQ).Records()); got != 2 {
		t.Fatalf("PTR records = %d, want 2", got)
	}
	clk.advance(n, time.Minute)
	deliver(t, n, 0, []dns.RR{&dns.PTR{Hdr: hdr(svcQ, dns.TypePTR, 3600, true), Ptr: dns.Fqdn(instQ)}})
	clk.advance(n, 1100*time.Millisecond)
	if got := len(n.Get(svcQ).Records()); got != 2 {
		t.Fatalf("PTR records after a flushing PTR = %d, want 2", got)
	}
}

// "first caller's retry config drives the shared discovery loop": the
// second caller's maximum interval of 30 s does not replace the first's
// 2 s. With no jitter (testNames' random is 0) the 2 s cap queries at
// 0, 1, 3, 5, 7 and 9 s — six in 10 s; the 30 s cap would query at 0, 1,
// 3 and 7 s.
func TestDnssdNamesFirstCallersRetriesDriveTheLoopParityMatterJS(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	s := n.Solicitor()
	name := n.Get(instQ)
	sol := Solicitation{Name: name, RecordTypes: []mdns.DNSType{mdns.DNSTypeSRV}}
	ctx, cancel := context.WithCancel(t.Context())
	done1, done2 := make(chan error, 1), make(chan error, 1)
	go func() {
		done1 <- s.Discover(ctx, Discovery{Solicitation: sol, Retries: fabricclock.RetrySchedule{MaximumInterval: 2 * time.Second}})
	}()
	waitFor(t, func() bool { return len(conn.queries(t)) == 1 })
	go func() {
		done2 <- s.Discover(ctx, Discovery{Solicitation: sol, Retries: fabricclock.RetrySchedule{MaximumInterval: 30 * time.Second}})
	}()
	waitFor(t, func() bool {
		joined := false
		inTurn(t, n, func() { joined = len(s.discovering[name].waiting) == 2 })
		return joined
	})
	clk.advance(n, 10*time.Second)
	if got := len(conn.queries(t)); got != 6 {
		t.Fatalf("queries in 10 s = %d, want 6 (the first caller's 2 s cap)", got)
	}
	cancel()
	for _, d := range []chan error{done1, done2} {
		if err := <-d; err != nil {
			t.Fatal(err)
		}
	}
}
