// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns_test

import (
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

// TestParseDNSMessage_LeavesOutWhatNoQueryCarries: a record or a question
// whose name, or whose target, has an empty label once its labels are joined
// with dots costs itself only. A label with a single dot in it stays: joined
// it is two labels.
func TestParseDNSMessage_LeavesOutWhatNoQueryCarries(t *testing.T) {
	t.Parallel()
	const typ = "_matterc._udp.local."
	b := responseOf(t,
		&dns.PTR{Hdr: header(typ, dns.TypePTR), Ptr: `a\.\.b.` + typ},
		&dns.SRV{Hdr: header("x."+typ, dns.TypeSRV), Target: `\.h.local.`, Port: 5540},
		&dns.A{Hdr: header(`h\..local.`, dns.TypeA), A: net.IPv4(192, 0, 2, 1)},
		&dns.PTR{Hdr: header(typ, dns.TypePTR), Ptr: `v1\.2.` + typ},
		&dns.SRV{Hdr: header("y."+typ, dns.TypeSRV), Target: ".", Port: 5540},
	)
	m, err := mdns.ParseDNSMessage(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Answers) != 2 || m.Answers[0].PTR != "v1.2._matterc._udp.local" || m.Answers[1].Name != "y._matterc._udp.local" {
		t.Fatalf("answers = %+v, want the PTR to v1.2 and the SRV of y", m.Answers)
	}

	q, err := (&dns.Msg{Question: []dns.Question{
		{Name: `a\.\.b.local.`, Qtype: dns.TypeA, Qclass: dns.ClassINET},
		{Name: "h.local.", Qtype: dns.TypeA, Qclass: dns.ClassINET},
	}}).Pack()
	if err != nil {
		t.Fatal(err)
	}
	if m, err = mdns.ParseDNSMessage(q); err != nil || len(m.Questions) != 1 || m.Questions[0].Name != "h.local" {
		t.Fatalf("questions = %+v, %v, want h.local alone", m.Questions, err)
	}
}

// TestPackDNSQueries_LeavesOutWhatDoesNotEncode: a question or a known answer
// that does not encode takes no other with it; the error names the question.
func TestPackDNSQueries_LeavesOutWhatDoesNotEncode(t *testing.T) {
	t.Parallel()
	good := mdns.DNSQuestion{Name: "h.local", Type: mdns.DNSTypeAAAA}
	bad := mdns.DNSQuestion{Name: "a..b.local", Type: mdns.DNSTypeSRV}
	known := []mdns.DNSRecord{
		{Name: "_matterc._udp.local", Type: mdns.DNSTypePTR, TTL: 120, PTR: "a..b._matterc._udp.local"},
		{Name: "_matterc._udp.local", Type: mdns.DNSTypePTR, TTL: 120, PTR: "c._matterc._udp.local"},
	}
	msgs, err := mdns.PackDNSQueries([]mdns.DNSQuestion{good}, known)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("%d messages, %v, want one", len(msgs), err)
	}
	m, err := mdns.ParseDNSMessage(msgs[0])
	if err != nil || len(m.Questions) != 1 || len(m.Answers) != 1 || m.Answers[0].PTR != "c._matterc._udp.local" {
		t.Fatalf("message = %+v, %v, want the question and the PTR to c", m, err)
	}

	msgs, err = mdns.PackDNSQueries([]mdns.DNSQuestion{bad, good}, nil)
	if err == nil || !strings.Contains(err.Error(), bad.Name) {
		t.Fatalf("error = %v, want one that names %s", err, bad.Name)
	}
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want the one with the other question", len(msgs))
	}
	if m, err = mdns.ParseDNSMessage(msgs[0]); err != nil || len(m.Questions) != 1 || m.Questions[0] != good {
		t.Fatalf("message = %+v, %v, want %+v alone", m, err, good)
	}
	if msgs, err = mdns.PackDNSQueries([]mdns.DNSQuestion{bad}, known); err == nil || len(msgs) != 0 {
		t.Fatalf("%d messages, %v, want none and an error: nothing is asked", len(msgs), err)
	}
}
