// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/datatype"
)

// TestNames_TTLHasACeiling: a record is cached for at most the ceiling,
// whatever TTL its sender states.
func TestNames_TTLHasACeiling(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 0xFFFFFFF0, false, "D=1")})
	recs := n.Get(instQ).Records()
	if len(recs) != 1 || recs[0].TTL != maxRecordTTL {
		t.Fatalf("records %+v, want one with TTL %v", recs, maxRecordTTL)
	}
	clk.advance(n, time.Duration(float64(maxRecordTTL)*DefaultTTLGraceFactor)+time.Second)
	if n.Has(instQ) {
		t.Fatal("the record outlived the ceiling")
	}
}

// TestNames_CachedRecordsAreBounded: the cache holds at most
// maxCachedRecords records; past it the record installed or refreshed
// longest ago goes, with its name once nothing keeps it.
func TestNames_CachedRecordsAreBounded(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	const perPacket = 50
	inst := func(i int) string { return fmt.Sprintf("%016X._matterc._udp.local", i) }
	host := func(i int) string { return fmt.Sprintf("h%d.local", i) }
	total, last := maxCachedRecords+2*perPacket, 0
	for first := 0; first < total; first += perPacket {
		var answers, extra []dns.RR
		for i := first; i < first+perPacket; i++ {
			answers = append(answers, srvRR(inst(i), host(i), 5540, 0xFFFFFFF0, false))
			extra = append(extra, aaaaRR(host(i), fmt.Sprintf("fd00::%x", i+1), 0xFFFFFFF0, false))
			last = i
		}
		deliver(t, n, 0, answers, extra...)
	}
	var cached int
	inTurn(t, n, func() { cached = n.ages.len() })
	if cached != maxCachedRecords {
		t.Fatalf("%d records cached after a flood, want the bound %d", cached, maxCachedRecords)
	}
	if names := nameCount(t, n); names > 2*maxCachedRecords {
		t.Fatalf("%d names cached", names)
	}
	if n.Has(inst(0)) || n.Has(host(0)) {
		t.Fatal("the oldest record and its target were kept")
	}
	if !n.Has(inst(last)) || !n.Get(host(last)).IsDiscovered() {
		t.Fatal("the newest record or its target is missing")
	}
}

// stagedAddresses counts the addresses staged under every host.
func stagedAddresses(t *testing.T, n *Names) (total int) {
	t.Helper()
	inTurn(t, n, func() { total = n.stagedCount })
	return total
}

// TestNames_StagedAddressesAreWithinTheCacheBound: addresses staged for
// hosts not in the cache count against maxCachedRecords together with the
// cached records, and one host stages at most maxStagedAddressesPerHost —
// whether a sender spreads them over one host or many.
func TestNames_StagedAddressesAreWithinTheCacheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		hosts, perHost int
		host           func(packet, host int) string
	}{
		{name: "one host", hosts: 1, perHost: 50, host: func(int, int) string { return "victim.local" }},
		{name: "many hosts", hosts: 50, perHost: 1, host: func(p, h int) string { return fmt.Sprintf("victim-%d-%d.local", p, h) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := testNames(t)
			k := 0
			for p := range 400 {
				answers := []dns.RR{txtRR(fmt.Sprintf("%016X._matterc._udp.local", p), 0xFFFFFFF0, false, "D=1")}
				var extra []dns.RR
				for h := range tc.hosts {
					for range tc.perHost {
						k++
						extra = append(extra, aaaaRR(tc.host(p, h), fmt.Sprintf("fd00::%x:%x", k>>16, k&0xFFFF), 0xFFFFFFF0, false))
					}
				}
				deliver(t, n, 0, answers, extra...)
			}
			staged := stagedAddresses(t, n)
			var cached int
			inTurn(t, n, func() { cached = n.ages.len() })
			if staged+cached > maxCachedRecords {
				t.Fatalf("%d staged addresses beside %d cached records — %d in all, past the bound of %d",
					staged, cached, staged+cached, maxCachedRecords)
			}
			if tc.hosts > 1 && staged+cached != maxCachedRecords {
				t.Fatalf("%d staged addresses and %d cached records, want the bound of %d used up", staged, cached, maxCachedRecords)
			}
			if tc.hosts == 1 && staged > maxStagedAddressesPerHost {
				t.Fatalf("one host stages %d addresses, want at most %d", staged, maxStagedAddressesPerHost)
			}
		})
	}
}

// TestNames_StagedHostReplaysAtMostItsBound: an SRV that names a host with
// staged addresses brings at most maxStagedAddressesPerHost of them into
// the cache, so the records discovered before stay discovered.
func TestNames_StagedHostReplaysAtMostItsBound(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	const legit = 50
	op := func(i int) string { return fmt.Sprintf("%016X-%016X._matter._tcp.local", 1, i) }
	opHost := func(i int) string { return fmt.Sprintf("op%d.local", i) }
	for i := range legit {
		deliver(t, n, 0, []dns.RR{srvRR(op(i), opHost(i), 5540, 120, true)}, aaaaRR(opHost(i), fmt.Sprintf("fd01::%x", i+1), 120, true))
	}
	for p := range 200 {
		answers := []dns.RR{txtRR(fmt.Sprintf("%016X._matterc._udp.local", p), 0xFFFFFFF0, false, "D=1")}
		extra := make([]dns.RR, 0, 50)
		for i := range 50 {
			extra = append(extra, aaaaRR("victim.local", fmt.Sprintf("fd00::%x:%x", p, i), 0xFFFFFFF0, false))
		}
		deliver(t, n, 0, answers, extra...)
	}
	deliver(t, n, 0, []dns.RR{srvRR(instQ, "victim.local", 5540, 120, true)})
	if got := len(n.Get("victim.local").Records()); got > maxStagedAddressesPerHost {
		t.Fatalf("the SRV brought %d staged addresses into the cache, want at most %d", got, maxStagedAddressesPerHost)
	}
	for i := range legit {
		if !n.Get(opHost(i)).IsDiscovered() {
			t.Fatalf("%s is no longer discovered after the staged host's replay", opHost(i))
		}
	}
}

// TestNames_StagedAddressGoesWhenACachedRecordWould: a staged address is
// dropped at its graced TTL, as a cached record is, not at the next
// prune.
func TestNames_StagedAddressGoesWhenACachedRecordWould(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 0xFFFFFFF0, true, "D=1")}, aRR("other.local", "192.0.2.4", 20, false))
	if staged := stagedAddresses(t, n); staged != 1 {
		t.Fatalf("%d staged addresses, want 1", staged)
	}
	clk.advance(n, time.Duration(float64(20*time.Second)*DefaultTTLGraceFactor)+time.Millisecond)
	if staged := stagedAddresses(t, n); staged != 0 {
		t.Fatalf("%d staged addresses past their graced TTL, before the prune interval %v", staged, stagedIPPruneInterval)
	}
}

// TestNames_CachedAddressesPerHostAreBounded: a host in the cache holds at
// most maxCachedAddressesPerHost A/AAAA records, whatever a sender
// announces for it; of addresses of one kind the one installed longest ago
// goes, as in the staging, and never one of the same packet.
func TestNames_CachedAddressesPerHostAreBounded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		perPacket int
	}{
		{name: "one packet", perPacket: 50},
		{name: "one address a packet", perPacket: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n, _, clk := testNames(t)
			deliver(t, n, 0, []dns.RR{srvRR(instQ, "victim.local", 5540, 120, true)}, aaaaRR("victim.local", "fd00::1", 120, false))
			last := ""
			for p := range 50 / tc.perPacket {
				clk.Advance(time.Millisecond)
				var answers []dns.RR
				for i := range tc.perPacket {
					last = fmt.Sprintf("fd00::%x:%x", p+1, i+1)
					answers = append(answers, aaaaRR("victim.local", last, 120, false))
				}
				deliver(t, n, 0, answers)
			}
			recs := n.Get("victim.local").Records()
			if len(recs) > maxCachedAddressesPerHost {
				t.Fatalf("victim.local holds %d addresses, want at most %d", len(recs), maxCachedAddressesPerHost)
			}
			var newest, first bool
			for _, r := range recs {
				newest = newest || r.IP.String() == last
				first = first || r.IP.String() == "fd00::1"
			}
			if first || newest != (tc.perPacket == 1) { // of one packet the first stay
				t.Fatalf("records %v: want the first fd00::1 gone and the newest %s kept if it came later than the others", recs, last)
			}
		})
	}
}

// TestNames_AHostsAddressKindsShareItsBound (#883): a host with more addresses
// than its bound keeps some of every kind, the same number whatever order they
// arrive in, cached and staged, and a service on it has them all to connect to.
func TestNames_AHostsAddressKindsShareItsBound(t *testing.T) {
	t.Parallel()
	const linkLocal, ula, ipv4 = 10, 2, 20
	ipv6First := make([]string, 0, linkLocal+ula+ipv4)
	for i := range linkLocal {
		ipv6First = append(ipv6First, fmt.Sprintf("fe80::%x", i+1))
	}
	for i := range ula {
		ipv6First = append(ipv6First, fmt.Sprintf("fd00::%x", i+1))
	}
	for i := range ipv4 {
		ipv6First = append(ipv6First, fmt.Sprintf("192.0.2.%d", i+1))
	}
	ipv4First := slices.Clone(ipv6First)
	slices.Reverse(ipv4First)
	for _, order := range []struct {
		name string
		ips  []string
	}{{"IPv6 first", ipv6First}, {"IPv4 first", ipv4First}} {
		for _, staged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, staged %t", order.name, staged), func(t *testing.T) {
				t.Parallel()
				n, _, clk := testNames(t)
				s := n.Service(opCFID, datatype.NodeID(opNode))
				defer s.Close()
				srv := srvRR(opQ, "many.local", 5540, 120, true)
				if !staged {
					deliver(t, n, 1, []dns.RR{srv})
				}
				for _, ip := range order.ips {
					clk.Advance(time.Millisecond)
					rr := aRR("many.local", ip, 120, false)
					if strings.Contains(ip, ":") {
						rr = aaaaRR("many.local", ip, 120, false)
					}
					deliver(t, n, 1, []dns.RR{txtRR(instQ, 120, true, "D=1")}, rr)
				}
				if staged {
					deliver(t, n, 1, []dns.RR{srv})
				}
				got := map[int]int{}
				for _, a := range s.Addresses() {
					got[SelectionPreference(a.IP)]++
				}
				want := map[int]int{PreferenceIPv6LinkLocal: 7, PreferenceIPv6ULA: ula, PreferenceIPv4: 7}
				if !maps.Equal(got, want) {
					t.Fatalf("the service has %v addresses by kind, want %v", got, want)
				}
			})
		}
	}
}

// TestCrowdedOut: the kind with the most addresses gives way, of two as large
// the less preferred, and in it the address held longest, so a fresh one
// replaces a stale one.
func TestCrowdedOut(t *testing.T) {
	t.Parallel()
	address := func(ip string, s int64) heldAddress {
		return heldAddress{ip: netip.MustParseAddr(ip), at: time.Unix(s, 0)}
	}
	held := []heldAddress{address("fe80::1", 1), address("fe80::2", 4), address("192.0.2.1", 3), address("192.0.2.2", 2)}
	for _, tc := range []struct {
		incoming heldAddress
		want     int
	}{
		{address("fe80::3", 5), 0}, // three link-local with it: the older one
		{address("192.0.2.3", 5), 3},
		{address("fd00::1", 5), 3}, // two and two: IPv4 is the less preferred
		{address("2001:db8::1", 5), 3},
		{address("fe80::3", 1), -1}, // it came with the oldest of its kind
		{address("fd00::1", 1), 3},  // a kind without a place gets one all the same
	} {
		if got := crowdedOut(held, tc.incoming); got != tc.want {
			t.Errorf("crowdedOut for %s at %v = %d, want %d", tc.incoming.ip, tc.incoming.at.Unix(), got, tc.want)
		}
	}
	held[1].retiring = true
	if got := crowdedOut(held, address("192.0.2.3", 5)); got != 1 {
		t.Errorf("crowdedOut = %d, want the retiring address 1", got)
	}
}

// TestNames_ARepeatedAnnouncementKeepsTheSameAddresses: a host that announces
// more addresses than its places keeps the same ones each time, cached and
// staged, so a peer's connection targets do not change with every announcement.
func TestNames_ARepeatedAnnouncementKeepsTheSameAddresses(t *testing.T) {
	t.Parallel()
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprintf("staged %t", staged), func(t *testing.T) {
			t.Parallel()
			n, _, clk := testNames(t)
			if !staged {
				deliver(t, n, 0, []dns.RR{srvRR(instQ, "many.local", 5540, 4500, true)})
			}
			kept := func() []string {
				var out []string
				inTurn(t, n, func() {
					if nm := n.maybeGet("many.local"); nm != nil {
						for _, r := range nm.records.values() {
							out = append(out, r.IP.String())
						}
						return
					}
					list, _ := n.stagedIPs.get("many.local")
					for _, s := range list {
						out = append(out, s.record.IP.String())
					}
				})
				slices.Sort(out)
				return out
			}
			var first []string
			for range 3 {
				clk.Advance(10 * time.Second)
				answers := append(make([]dns.RR, 0, 25), txtRR(instQ, 4500, true, "D=1"))
				for i := range 12 {
					answers = append(answers, aaaaRR("many.local", fmt.Sprintf("fe80::%x", i+1), 120, true), aRR("many.local", fmt.Sprintf("192.0.2.%d", i+1), 120, true))
				}
				deliver(t, n, 1, answers)
				got := kept()
				if len(got) != maxCachedAddressesPerHost {
					t.Fatalf("%d addresses kept, want %d: %v", len(got), maxCachedAddressesPerHost, got)
				}
				if first == nil {
					first = got
				} else if !slices.Equal(got, first) {
					t.Fatalf("kept %v, before %v", got, first)
				}
			}
		})
	}
}

// TestNames_FloodEvictsUnresolvedNamesFirst: past maxCachedRecords the
// cache evicts the records of names no resolution observes before those
// of names one does: a resolving service keeps its service and host
// records through an overflow of other names, and without the resolution
// the same overflow evicts them.
func TestNames_FloodEvictsUnresolvedNamesFirst(t *testing.T) {
	t.Parallel()
	for _, resolving := range []bool{true, false} {
		t.Run(fmt.Sprintf("resolving=%v", resolving), func(t *testing.T) {
			t.Parallel()
			n, _, _ := testNames(t)
			deliver(t, n, 0, []dns.RR{srvRR(opQ, "ctrl.local", 5540, 4500, false)}, aaaaRR("ctrl.local", "fd00::7", 4500, false))
			if resolving {
				s := n.Service(opCFID, datatype.NodeID(opNode))
				defer s.Close()
			}
			const perPacket = 50
			inst := func(i int) string { return fmt.Sprintf("%016X._matterc._udp.local", i) }
			host := func(i int) string { return fmt.Sprintf("h%d.local", i) }
			for first := 0; first < maxCachedRecords+2*perPacket; first += perPacket {
				var answers, extra []dns.RR
				for i := first; i < first+perPacket; i++ {
					answers = append(answers, srvRR(inst(i), host(i), 5540, 4500, false))
					extra = append(extra, aaaaRR(host(i), fmt.Sprintf("fd00::%x", i+0x100), 4500, false))
				}
				deliver(t, n, 0, answers, extra...)
			}
			var cached int
			inTurn(t, n, func() { cached = n.ages.len() })
			if cached > maxCachedRecords {
				t.Fatalf("%d records cached, want at most %d", cached, maxCachedRecords)
			}
			kept := n.Has(opQ) && n.Get(opQ).IsDiscovered() && n.Has("ctrl.local") && n.Get("ctrl.local").IsDiscovered()
			if kept != resolving {
				t.Fatalf("the peer's records kept: %v, want %v", kept, resolving)
			}
		})
	}
}
