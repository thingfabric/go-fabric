// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Tests of the cache. TestNames_StagedAddressReplayedWhenAnSRVNamesTheHost,
// TestNames_StagedGoodbyeAndFlushAndPrune and
// TestNames_QueryKnownAnswersAreNotCached port cases of matter.js
// packages/general/test/net/dns-sd/DnssdNamesTest.ts, as
// script/testparity/register.json records; the others are the module's own.

package discovery

import (
	"fmt"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

const (
	instQ = "ABCDEF0123456789._matterc._udp.local"
	hostQ = "node1.local"
)

func TestNames_SRVTargetAddressesEnterWithTheSRV(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 0,
		[]dns.RR{srvRR(instQ, hostQ, 5540, 120, true)},
		aRR(hostQ, "192.0.2.1", 120, true), aaaaRR(hostQ, "fd00::1", 120, true),
	)
	if !n.Has(instQ) || !n.Has(hostQ) {
		t.Fatal("instance and SRV target must be cached")
	}
	host := n.Get(hostQ)
	if got := len(host.Records()); got != 2 {
		t.Fatalf("host records = %d, want 2 (A and AAAA)", got)
	}
	if !host.IsDiscovered() {
		t.Fatal("host must be discovered")
	}
}

func TestNames_UnrelatedRecordsStayOut(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR("printer._ipp._tcp.local", "printer.local", 631, 120, false)}, aRR("printer.local", "192.0.2.9", 120, false))
	if n.Has("printer._ipp._tcp.local") || n.Has("printer.local") {
		t.Fatal("a non-Matter service must not enter the cache")
	}
	if got := len(n.DiscoveredNames()); got != 0 {
		t.Fatalf("discovered = %d", got)
	}
}

func TestNames_QueryKnownAnswersAreNotCached(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(instQ), dns.TypeSRV)
	m.Answer = []dns.RR{srvRR(instQ, hostQ, 5540, 120, false)}
	b, _ := m.Pack()
	inTurn(t, n, func() { n.handleMessage(mdnsResponse(b, 0)) })
	if n.Has(instQ) {
		t.Fatal("a query's known answer must not be cached")
	}
	inTurn(t, n, func() { n.handleMessage(mdnsResponse([]byte{1, 2, 3}, 0)) })
}

func TestNames_StagedAddressReplayedWhenAnSRVNamesTheHost(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	// The TXT makes the packet relevant; the A for a host nobody named yet
	// is staged.
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 120, true, "D=3840")}, aRR(hostQ, "192.0.2.1", 120, true))
	if n.Has(hostQ) {
		t.Fatal("staged host must not be a name yet")
	}
	stagedAt := clk.Now()
	clk.advance(n, 2*time.Second)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true)})
	recs := n.Get(hostQ).Records()
	if len(recs) != 1 || recs[0].IP.String() != "192.0.2.1" {
		t.Fatalf("host records = %+v", recs)
	}
	if !recs[0].InstalledAt.Equal(stagedAt) {
		t.Fatalf("replayed record installed at %v, want the original receive time %v", recs[0].InstalledAt, stagedAt)
	}
}

func TestNames_IrrelevantPacketIsNotStaged(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 0, nil, aRR(hostQ, "192.0.2.1", 120, false))
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true)})
	if got := len(n.Get(hostQ).Records()); got != 0 {
		t.Fatalf("host records = %d, want 0: an address from an irrelevant packet must not be staged", got)
	}
}

// TestNames_StagedGoodbyeAndFlushAndPrune: what is staged for a host shows
// in the records an SRV naming the host brings into the cache.
func TestNames_StagedGoodbyeAndFlushAndPrune(t *testing.T) {
	t.Parallel()
	relevant := []dns.RR{txtRR(instQ, 120, true, "D=1")}
	replayed := func(t *testing.T, n *Names) []string {
		t.Helper()
		deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true)})
		recs := n.Get(hostQ).Records()
		ips := make([]string, 0, len(recs))
		for i := range recs {
			ips = append(ips, recs[i].IP.String())
		}
		return ips
	}
	for _, tc := range []struct {
		name  string
		stage func(t *testing.T, n *Names, clk *fakeClock)
		want  []string
	}{
		{"a goodbye removes its address", func(t *testing.T, n *Names, _ *fakeClock) {
			t.Helper()
			deliver(t, n, 0, relevant, aRR(hostQ, "192.0.2.1", 120, true), aRR(hostQ, "192.0.2.2", 120, false))
			deliver(t, n, 0, nil, aRR(hostQ, "192.0.2.2", 0, false))
		}, []string{"192.0.2.1"}},
		{"a cache-flush two seconds later supersedes", func(t *testing.T, n *Names, clk *fakeClock) {
			t.Helper()
			deliver(t, n, 0, relevant, aRR(hostQ, "192.0.2.1", 120, true))
			clk.advance(n, 2*time.Second)
			deliver(t, n, 0, relevant, aRR(hostQ, "192.0.2.3", 120, true))
		}, []string{"192.0.2.3"}},
		{"a goodbye for the last address empties the host", func(t *testing.T, n *Names, _ *fakeClock) {
			t.Helper()
			deliver(t, n, 0, relevant, aRR(hostQ, "192.0.2.3", 120, true))
			deliver(t, n, 0, nil, aRR(hostQ, "192.0.2.3", 0, false))
			if staged := stagedAddresses(t, n); staged != 0 {
				t.Errorf("staged = %d after the last goodbye", staged)
			}
		}, []string{}},
		{"an expired address goes", func(t *testing.T, n *Names, clk *fakeClock) {
			t.Helper()
			deliver(t, n, 0, relevant, aRR(hostQ, "192.0.2.4", 20, false))
			clk.advance(n, 2*time.Minute)
			if staged := stagedAddresses(t, n); staged != 0 {
				t.Errorf("staged = %d past the lifetime", staged)
			}
		}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n, _, clk := testNames(t)
			tc.stage(t, n, clk)
			if got := replayed(t, n); !equalStrings(got, tc.want) {
				t.Fatalf("replayed %v, want %v", got, tc.want)
			}
		})
	}
}

// TestNames_PruneKeepsStagedHostsUpToTheMark: at the high-water mark
// itself the timer drops no host.
func TestNames_PruneKeepsStagedHostsUpToTheMark(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	hosts := make([]dns.RR, 0, stagedIPMaxHosts)
	for i := range stagedIPMaxHosts {
		hosts = append(hosts, aRR(fmt.Sprintf("h%d.local", i), "192.0.2.1", 120, false))
	}
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 120, true, "D=1")}, hosts...)
	clk.advance(n, stagedIPPruneInterval)
	if got := stagedAddresses(t, n); got != stagedIPMaxHosts {
		t.Fatalf("staged hosts = %d, want all %d", got, stagedIPMaxHosts)
	}
}

// TestNames_PruneCapsStagedHosts: past the high-water mark the timer drops
// the hosts touched longest ago, down to the low one.
func TestNames_PruneCapsStagedHosts(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	host := func(i int) string { return fmt.Sprintf("h%d.local", i) }
	hosts := make([]dns.RR, 0, stagedIPMaxHosts+1)
	for i := range stagedIPMaxHosts + 1 {
		hosts = append(hosts, aRR(host(i), "192.0.2.1", 120, false))
	}
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 120, true, "D=1")}, hosts...)
	if got := stagedAddresses(t, n); got != stagedIPMaxHosts+1 {
		t.Fatalf("staged hosts = %d before the prune", got)
	}
	clk.advance(n, stagedIPPruneInterval)
	if got := stagedAddresses(t, n); got != stagedIPMinHosts {
		t.Fatalf("staged hosts = %d, want %d", got, stagedIPMinHosts)
	}
	dropped := stagedIPMaxHosts + 1 - stagedIPMinHosts
	deliver(t, n, 0, []dns.RR{srvRR(instQ, host(dropped-1), 5540, 120, false), srvRR(instQ, host(dropped), 5540, 120, false)})
	if n.Get(host(dropped-1)).IsDiscovered() || !n.Get(host(dropped)).IsDiscovered() {
		t.Fatal("the hosts dropped are not the ones touched longest ago")
	}
}

func TestNames_ExpiryRemovesRecordsAndTheName(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{txtRR(instQ, 20, false, "D=1")})
	if !n.Has(instQ) {
		t.Fatal("cached")
	}
	clk.advance(n, 20*time.Second)
	if !n.Has(instQ) {
		t.Fatal("the grace factor keeps the record past its TTL")
	}
	clk.advance(n, 2*time.Second)
	if n.Has(instQ) {
		t.Fatal("an expired record's unobserved name must go")
	}
}

func TestNames_ChangesAreCoalescedPerTask(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	var got []Changes
	inTurn(t, n, func() {
		nm := n.get(instQ)
		nm.observe(func(c Changes) { got = append(got, c) })
	})
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true), txtRR(instQ, 120, true, "D=1")})
	inTurn(t, n, func() {
		if len(got) != 1 || len(got[0].Updated) != 2 || got[0].Name.QName() != instQ {
			t.Errorf("changes = %+v, want one batch with two updates", got)
		}
	})
}

func TestNames_SourceInterfaceKeptForAAAAOnly(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 7, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true)}, aRR(hostQ, "192.0.2.1", 120, true), aaaaRR(hostQ, "fe80::1", 120, true))
	for _, r := range n.Get(hostQ).Records() {
		want := ""
		if r.Type == mdns.DNSTypeAAAA {
			want = "eth7"
		}
		if r.SourceIntf != want {
			t.Errorf("%v SourceIntf = %q, want %q", r.Type, r.SourceIntf, want)
		}
	}
}

func TestNames_DependencyReleasedWithTheSRV(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, true)})
	if !n.Has(hostQ) {
		t.Fatal("the SRV keeps its target name")
	}
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 0, false)})
	clk.advance(n, 2*time.Second)
	if n.Has(instQ) || n.Has(hostQ) {
		t.Fatal("instance and target must go once the SRV is gone")
	}
}

func TestNames_ClosedCacheRefusesWork(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	_ = n.Close()
	_ = n.Close()
	if !conn.closed {
		t.Fatal("Close must close the connection")
	}
	if n.Has(instQ) || n.DiscoveredNames() != nil {
		t.Fatal("a closed cache answers empty")
	}
	if nm := n.Get(instQ); nm.QName() != instQ || nm.IsDiscovered() || nm.Records() != nil || nm.Parameters() != nil {
		t.Fatal("a closed cache hands out a detached, empty name")
	}
}

func TestNames_InterfaceNameOf(t *testing.T) {
	t.Parallel()
	if interfaceNameOf(0) != "" || interfaceNameOf(1<<30) != "" {
		t.Fatal("unknown interface indices have no name")
	}
}

func TestNames_Constructors(t *testing.T) {
	t.Parallel()
	conn := newFakeConn()
	n := NewNames(conn, nil)
	if n.Has(instQ) {
		t.Fatal("empty cache")
	}
	_ = n.Close()
	if !conn.closed {
		t.Fatal("NewNames owns the connection")
	}
	live, err := Open(nil)
	if err != nil {
		t.Skipf("no multicast here: %v", err)
	}
	_ = live.Close()
}

// TestName_HoldsCountOnTheirOwn: a name without a record stays while any hold of
// it does, one released twice counted once; it counts as resolved while one of
// its holds is a resolution's.
func TestName_HoldsCountOnTheirOwn(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	has := func(qname string) (ok bool) {
		t.Helper()
		inTurn(t, n, func() { ok = n.has(qname) })
		return ok
	}
	var first, second *nameHold
	inTurn(t, n, func() {
		nm := n.get(instQ)
		first, second = nm.keep(), nm.follow(nil, true)
		if !nm.isResolved() {
			t.Error("a resolution's hold does not count as one")
		}
	})
	inTurn(t, n, func() { first.release(); first.release() })
	if !has(instQ) {
		t.Fatal("the name went with one of its two holds")
	}
	inTurn(t, n, func() {
		second.release()
		if second.name.isResolved() {
			t.Error("the name counts as resolved after the resolution's hold")
		}
	})
	if has(instQ) {
		t.Fatal("the name stays without a hold or a record")
	}
}

// TestName_SRVRecordsEachKeepTheirHost: of two SRV records that name one target
// host, on two ports, the one that stays keeps the host in the cache.
func TestName_SRVRecordsEachKeepTheirHost(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(instQ, hostQ, 5540, 120, false), srvRR(instQ, hostQ, 5541, 120, false)})
	inTurn(t, n, func() {
		nm := n.get(instQ)
		nm.deleteRecord(nm.records.values()[0])
	})
	if !n.Has(hostQ) {
		t.Fatal("the target host went with one of the two SRV records that name it")
	}
}
