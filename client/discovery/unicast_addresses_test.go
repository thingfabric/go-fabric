// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/datatype"
)

// TestNames_OnlyUnicastAddressesAreCached: of the addresses a host's records
// name, a service and a host watch have those one datagram can reach one host
// at, loopback among them, whether the records come after the SRV or before it.
func TestNames_OnlyUnicastAddressesAreCached(t *testing.T) {
	t.Parallel()
	const host = "h.local"
	addresses := []dns.RR{
		aaaaRR(host, "ff02::1", 120, false), aaaaRR(host, "::", 120, false),
		aRR(host, "255.255.255.255", 120, false), aRR(host, "224.0.0.251", 120, false), aRR(host, "0.0.0.0", 120, false),
		aaaaRR(host, "fd00::7", 120, false), aRR(host, "127.0.0.1", 120, false), aRR(host, "192.0.2.7", 120, false),
	}
	want := []string{"fd00::7", "127.0.0.1", "192.0.2.7"}
	for _, staged := range []bool{false, true} {
		n, _, _ := testNames(t)
		s := n.Service(opCFID, datatype.NodeID(opNode))
		t.Cleanup(func() { s.Close() })
		srv := []dns.RR{srvRR(opQ, host, 5540, 120, true)}
		if staged {
			deliver(t, n, 7, []dns.RR{txtRR(instQ, 120, true, "D=1")}, addresses...)
			deliver(t, n, 7, srv)
		} else {
			deliver(t, n, 7, srv, addresses...)
		}
		addrs := s.Addresses()
		got := make([]string, 0, len(addrs))
		for _, a := range addrs {
			got = append(got, a.IP.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("staged %v: the service has %v, want %v", staged, got, want)
		}
		if st := n.Host(host); !slices.Equal(st.Addresses, []netip.Addr{netip.MustParseAddr("fd00::7"), netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.0.2.7")}) {
			t.Errorf("staged %v: the host has %v, want %v", staged, st.Addresses, want)
		}
	}
}
