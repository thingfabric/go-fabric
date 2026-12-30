// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// recordsOf counts the records of qname by type.
func recordsOf(n *Names, qname string) map[mdns.DNSType]int {
	out := map[mdns.DNSType]int{}
	records := n.Get(qname).Records()
	for i := range records {
		out[records[i].Type]++
	}
	return out
}

// TestNames_ATXTRecordOfNoUsableSizeStaysOut: a TXT record is cached up to
// maxTXTBytes on the wire and maxTXTEntries entries, and one past either is
// left out while the rest of its packet is taken.
func TestNames_ATXTRecordOfNoUsableSizeStaysOut(t *testing.T) {
	t.Parallel()
	entry := func(i, length int) string { return fmt.Sprintf("%03d=", i) + strings.Repeat("x", length-5) } // length with its octet
	entries := func(count, length int) (out []string) {
		for i := range count {
			out = append(out, entry(i, length))
		}
		return out
	}
	for _, c := range []struct {
		name    string
		entries []string
		kept    bool
	}{
		{"at the size", entries(13, 100), true},
		{"past the size", append(entries(13, 100), ""), false},
		{"at the count", entries(maxTXTEntries, 6), true},
		{"past the count", entries(maxTXTEntries+1, 6), false},
		{"empty strings", make([]string, 8800), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := testNames(t)
			deliver(t, n, 0, []dns.RR{txtRR(instQ, 120, true, c.entries...), srvRR(instQ, hostQ, 5540, 120, true)})
			got := recordsOf(n, instQ)
			if got[mdns.DNSTypeSRV] != 1 || got[mdns.DNSTypeTXT] == 1 != c.kept {
				t.Fatalf("records %v, want the SRV, and the TXT kept: %v", got, c.kept)
			}
		})
	}
}

// TestNames_RecordsPerNameAreBounded: a name holds a few TXT and SRV records.
// Past the bound the one installed longest ago goes, so what a responder says
// last is there, and none gives way to one of its own packet.
func TestNames_RecordsPerNameAreBounded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		typ   mdns.DNSType
		bound int
		rr    func(i int) dns.RR
	}{
		{mdns.DNSTypeTXT, maxCachedTXTPerName, func(i int) dns.RR { return txtRR(opQ, 4500, false, fmt.Sprintf("SII=%d", i)) }},
		{mdns.DNSTypeSRV, maxCachedSRVPerName, func(i int) dns.RR { return srvRR(opQ, fmt.Sprintf("h%d.local", i), 5540, 4500, false) }},
	} {
		t.Run(c.typ.String(), func(t *testing.T) {
			t.Parallel()
			n, _, clk := testNames(t)
			s := n.Service(opCFID, datatype.NodeID(opNode))
			defer s.Close()
			for i := range 100 {
				clk.Advance(time.Millisecond)
				deliver(t, n, 0, []dns.RR{c.rr(i)})
			}
			recs := n.Get(opQ).Records()
			if len(recs) != c.bound {
				t.Fatalf("%d records after 100, want %d", len(recs), c.bound)
			}
			if last := recs[len(recs)-1]; c.typ == mdns.DNSTypeTXT && string(last.TXT[0]) != "SII=99" || c.typ == mdns.DNSTypeSRV && last.SRV.Target != "h99.local" {
				t.Fatalf("the newest record is %+v, want number 99", last)
			}
			// One packet: its first records stay.
			clk.Advance(time.Millisecond)
			packet := make([]dns.RR, 100)
			for i := range packet {
				packet[i] = c.rr(1000 + i)
			}
			deliver(t, n, 0, packet)
			if recs = n.Get(opQ).Records(); len(recs) != c.bound || recs[0].InstalledAt != clk.Now() {
				t.Fatalf("records %+v after a packet of 100, want its first %d", recs, c.bound)
			}
		})
	}
}

// TestNames_PointersPerNameAreBounded: a service type names at most
// maxCachedPTRPerName instances. The pointers to instances with records in the
// cache stay when others need the room, so a device that was found is not lost
// to names nobody serves.
func TestNames_PointersPerNameAreBounded(t *testing.T) {
	t.Parallel()
	const typ = "_matterc._udp.local"
	n, _, clk := testNames(t)
	inTurn(t, n, func() { n.get(typ).keep() })
	deliver(t, n, 0, []dns.RR{ptrRR(typ, instQ, 4500), srvRR(instQ, hostQ, 5540, 4500, true)})
	const perPacket = 100
	for first := 0; first < 2*maxCachedPTRPerName; first += perPacket {
		clk.Advance(time.Millisecond)
		packet := make([]dns.RR, 0, perPacket)
		for i := range perPacket {
			packet = append(packet, ptrRR(typ, fmt.Sprintf("%016X.%s", first+i, typ), 4500))
		}
		deliver(t, n, 0, packet)
	}
	recs := n.Get(typ).Records()
	if len(recs) > maxCachedPTRPerName || len(recs) < maxCachedPTRPerName/2 {
		t.Fatalf("%d pointers, want at most %d and most of them", len(recs), maxCachedPTRPerName)
	}
	if recs[0].PTR != instQ {
		t.Fatalf("the first pointer is %s, want the one to %s, which has an SRV", recs[0].PTR, instQ)
	}
}

// TestNames_CachedBytesAreBounded: the records are held to maxCachedBytes as
// well, whatever each of them brings; the records of a name a resolution
// follows go last.
func TestNames_CachedBytesAreBounded(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	s := n.Service(opCFID, datatype.NodeID(opNode))
	defer s.Close()
	deliver(t, n, 0, []dns.RR{srvRR(opQ, "ctrl.local", 5540, 4500, true), txtRR(opQ, 4500, true, "SII=500")}, aaaaRR("ctrl.local", "fd00::7", 4500, true))
	large := make([]string, 5)
	for i := range large {
		large[i] = strings.Repeat("x", 255)
	}
	name := func(i int) string { return fmt.Sprintf("%016X._matterc._udp.local", i) }
	const flood = 4096
	for i := range flood {
		clk.Advance(time.Microsecond)
		deliver(t, n, 0, []dns.RR{txtRR(name(i), 4500, true, large...)})
	}
	var held, records int
	inTurn(t, n, func() { held, records = n.ages.bytes, n.ages.len() })
	if held > maxCachedBytes || held < maxCachedBytes*9/10 {
		t.Fatalf("%d bytes held in %d records, want the bound %d used and kept", held, records, maxCachedBytes)
	}
	if n.Has(name(0)) || !n.Has(name(flood-1)) {
		t.Fatal("want the first name of the flood gone and the last there")
	}
	if len(s.Addresses()) != 1 || !s.HasTXTRecord() {
		t.Fatal("the followed service lost its records")
	}
	// The count is what the records are: none left, nothing held.
	inTurn(t, n, func() {
		for rec := n.ages.oldest(); rec != nil; rec = n.ages.oldest() {
			n.ages.remove(rec)
		}
		held = n.ages.bytes
	})
	if held != 0 {
		t.Fatalf("%d bytes counted without a record", held)
	}
}
