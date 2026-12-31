// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

// TestNames_ASearchGoesOnBesideATargetNoQueryCarries: a PTR or an SRV whose
// target does not go into a query is not cached, and the queries for the name
// it stands under go on.
func TestNames_ASearchGoesOnBesideATargetNoQueryCarries(t *testing.T) {
	t.Parallel()
	const typ = "_matterc._udp.local"
	for _, c := range []struct {
		name  string
		qname string
		typ   mdns.DNSType
		rr    dns.RR
	}{
		{"PTR", typ, mdns.DNSTypePTR, ptrRR(typ, `a\.\.b.`+typ, 4500)},
		{"SRV", opQ, mdns.DNSTypeSRV, srvRR(opQ, `a\.\.b.local`, 5540, 4500, false)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n, conn, clk := testNames(t)
			nm := n.Get(c.qname)
			n.turn(func() {
				n.solicitor.discover(&solicitation{name: nm, types: []mdns.DNSType{c.typ}}, DefaultRetries)
			})
			deliver(t, n, 0, []dns.RR{c.rr})
			if got := nm.Records(); len(got) != 0 {
				t.Fatalf("cached %+v, want nothing", got)
			}
			conn.reset()
			clk.advance(n, 10*time.Minute)
			if got := len(conn.queries(t)); got < 5 {
				t.Fatalf("%d queries in ten minutes, want the retries to go on", got)
			}
			if !asked(t, conn, c.qname, c.typ) {
				t.Fatalf("no query asks for %s", c.qname)
			}
		})
	}
}

// TestSolicitor_AnUnencodableNameTakesNoOtherWithIt: of two names asked for in
// one turn the one that does not encode is reported, the other asked.
func TestSolicitor_AnUnencodableNameTakesNoOtherWithIt(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	bad, good := n.Get("a..b.local"), n.Get("h.local")
	inTurn(t, n, func() {
		n.solicitor.solicit(&solicitation{name: bad, types: []mdns.DNSType{mdns.DNSTypeA}})
		n.solicitor.solicit(&solicitation{name: good, types: []mdns.DNSType{mdns.DNSTypeA}})
	})
	if !asked(t, conn, "h.local", mdns.DNSTypeA) {
		t.Fatal("h.local was not asked for")
	}
}
