// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns_test

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

// FuzzParseDNSMessage feeds ParseDNSMessage the datagrams any host on the
// link can multicast. The browser parses every one of them. Invariant: it
// parses or returns an error and never panics. A parsed message holds no
// more records and questions than the input has bytes, so a short packet
// cannot claim a large allocation. And every question and record it returns
// goes into a query again: the browser asks for the names it read and lists
// the records it holds as known answers.
func FuzzParseDNSMessage(f *testing.F) {
	known := []mdns.DNSRecord{
		{Name: "h.local", Type: mdns.DNSTypeA, TTL: 120, IP: netip.MustParseAddr("192.0.2.1")},
		{Name: "h.local", Type: mdns.DNSTypeAAAA, TTL: 120, IP: netip.MustParseAddr("fe80::1")},
		{Name: "_matterc._udp.local", Type: mdns.DNSTypePTR, TTL: 4500, PTR: "AB._matterc._udp.local"},
		{Name: "AB._matterc._udp.local", Type: mdns.DNSTypeSRV, TTL: 120, SRV: mdns.DNSSRV{Target: "h.local", Port: 5540}},
		{Name: "AB._matterc._udp.local", Type: mdns.DNSTypeTXT, TTL: 4500, TXT: [][]byte{[]byte("D=3840"), []byte("CM=1")}},
	}
	b, err := mdns.PackDNSQuery([]mdns.DNSQuestion{{Name: "_matterc._udp.local", Type: mdns.DNSTypePTR}}, known)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(b)
	f.Add([]byte{})
	f.Add([]byte{1})
	f.Add(make([]byte, 12))
	f.Add(responseOf(f, &dns.PTR{Hdr: header("_matterc._udp.local.", dns.TypePTR), Ptr: `a\.\.b._matterc._udp.local.`}))
	f.Add(responseOf(f, &dns.SRV{Hdr: header(`\.x\000\\.local.`, dns.TypeSRV), Target: `h\..local.`, Port: 1}))
	f.Fuzz(func(t *testing.T, msg []byte) {
		if len(msg) > 1<<16 {
			return
		}
		m, err := mdns.ParseDNSMessage(msg)
		if err != nil {
			return
		}
		n := len(m.Questions) + len(m.Answers) + len(m.Authorities) + len(m.Additional)
		if n > len(msg) {
			t.Fatalf("parsed %d questions and records from %d bytes", n, len(msg))
		}
		for _, q := range m.Questions {
			if _, err := mdns.PackDNSQuery([]mdns.DNSQuestion{q}, nil); err != nil {
				t.Fatalf("the question %+v does not go into a query: %v", q, err)
			}
		}
		for _, r := range slices.Concat(m.Answers, m.Authorities, m.Additional) {
			asked := []mdns.DNSQuestion{{Name: r.Name, Type: r.Type}, {Name: r.PTR, Type: mdns.DNSTypeSRV}, {Name: r.SRV.Target, Type: mdns.DNSTypeAAAA}}
			if _, err := mdns.PackDNSQuery(asked, []mdns.DNSRecord{r}); err != nil {
				t.Fatalf("the record %+v does not go into a query: %v", r, err)
			}
		}
	})
}

func header(name string, rrtype uint16) dns.RR_Header {
	return dns.RR_Header{Name: name, Rrtype: rrtype, Class: dns.ClassINET, Ttl: 120}
}

// responseOf is an mDNS response with rrs as its answers.
func responseOf(tb testing.TB, rrs ...dns.RR) []byte {
	tb.Helper()
	b, err := (&dns.Msg{MsgHdr: dns.MsgHdr{Response: true}, Answer: rrs}).Pack()
	if err != nil {
		tb.Fatal(err)
	}
	return b
}
