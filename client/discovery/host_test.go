// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func addrs(ss ...string) []netip.Addr {
	out := make([]netip.Addr, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParseAddr(s)
	}
	return out
}

// TestHost reads the addresses of an SRV target from the cache, the
// link-local one with the zone of its arrival interface, and leaves the
// cache as it was.
func TestHost(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	if st := n.Host("Nobody.local."); st.Host != "Nobody.local" || st.Addresses != nil || n.Has("nobody.local") {
		t.Fatalf("an unknown host: %+v, cached %v", st, n.Has("nobody.local"))
	}
	deliver(t, n, 7, []dns.RR{srvRR(brInst, brHost, 49154, 120, true)},
		aRR(brHost, "192.0.2.10", 120, true),
		aaaaRR(brHost, "fe80::1", 120, true),
		aaaaRR(brHost, "fd00::1", 120, true))
	st := n.Host("KITCHEN-BR.local")
	if want := addrs("192.0.2.10", "fe80::1%"+n.interfaceName(7), "fd00::1"); st.Host != brHost || !slices.Equal(st.Addresses, want) {
		t.Fatalf("host %+v, want %v", st, want)
	}
	_ = n.Close()
	if st := n.Host(brHost); st.Host != brHost || st.Addresses != nil {
		t.Fatalf("on a closed cache: %+v", st)
	}
}

// TestWatchHost reports each change of a host's addresses, the loss of the
// last one included, admits the records of a host no SRV names, and
// reports nothing after stop, which lets the name go.
func TestWatchHost(t *testing.T) {
	t.Parallel()
	n, _, clk := testNames(t)
	var states []HostState
	stop := n.WatchHost(brHost+".", func(st HostState) { states = append(states, st) })
	if len(states) != 0 {
		t.Fatalf("told without a change: %+v", states)
	}
	deliver(t, n, 0, []dns.RR{aRR(brHost, "192.0.2.10", 120, true), aaaaRR(brHost, "fd00::1", 120, true)})
	if want := addrs("192.0.2.10", "fd00::1"); len(states) != 1 || states[0].Host != brHost || !slices.Equal(states[0].Addresses, want) {
		t.Fatalf("one packet: %+v, want one state with %v", states, want)
	}
	clk.advance(n, time.Hour)
	if last := states[len(states)-1]; last.Addresses != nil {
		t.Fatalf("after expiry: %+v", last)
	}
	if !n.Has(brHost) {
		t.Fatal("a watched host left the cache")
	}
	before := len(states)
	stop()
	stop()
	if n.Has(brHost) {
		t.Fatal("stop left the name in the cache")
	}
	deliver(t, n, 0, []dns.RR{srvRR(brInst, brHost, 49154, 120, true), aRR(brHost, "192.0.2.11", 120, true)})
	if len(states) != before {
		t.Fatalf("told after stop: %+v", states[before:])
	}
}

// TestWatchHost_StoppedBeforeItsTurn: a change already queued when stop
// returns is not told, and stop may be called from the callback.
func TestWatchHost_StoppedBeforeItsTurn(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	stops := make([]func(), 0, 2)
	told := 0
	for range 2 {
		stops = append(stops, n.WatchHost(brHost, func(HostState) {
			told++
			for _, stop := range stops {
				stop()
			}
		}))
	}
	deliver(t, n, 0, []dns.RR{aRR(brHost, "192.0.2.10", 120, true)})
	if told != 1 {
		t.Fatalf("told %d times, want the one before both stopped", told)
	}
}

// TestWatchHost_OnAClosedCache returns a stop that does nothing.
func TestWatchHost_OnAClosedCache(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	_ = n.Close()
	n.WatchHost(brHost, func(HostState) { t.Error("called") })()
}
