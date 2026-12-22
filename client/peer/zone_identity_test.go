// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// The peer's own comparisons of addresses, held to what an address is
// (candidates.go): its interface belongs to it, spelled either way.

// loopback is the name of the interface with index 1.
func loopback(t *testing.T) string {
	t.Helper()
	ifi, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatalf("the loopback interface: %v", err)
	}
	return ifi.Name
}

// TestBusyFromTheProvenAddressOnAnotherInterface: a Busy from the proven
// link-local address and port, but on another interface, may be another
// node's: it holds the attempt that received it and not the peer. On the
// proven interface it holds the peer, whether the stored address names the
// interface or gives its index.
func TestBusyFromTheProvenAddressOnAnotherInterface(t *testing.T) {
	t.Parallel()
	lo := loopback(t)
	busy := &exchange.StatusReportError{Report: mrp.StatusReport{General: mrp.GeneralStatusBusy, Protocol: uint16(mrp.SecureChannelStatusBusy), Data: busyData(500)}}
	for _, tc := range []struct {
		name, proven, from string
		holds              bool
	}{
		{"another interface", "[fe80::1%" + lo + "]:5540", "[fe80::1%other0]:5540", false},
		{"another interface, the proven one by index", "[fe80::1%1]:5540", "[fe80::1%other0]:5540", false},
		{"the proven interface", "[fe80::1%" + lo + "]:5540", "[fe80::1%" + lo + "]:5540", true},
		{"the proven interface by index", "[fe80::1%1]:5540", "[fe80::1%" + lo + "]:5540", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, nil)
			p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(tc.proven)})
			if err != nil {
				t.Fatal(err)
			}
			c := &connection{p: p, timing: h.set.Timing()}
			att := &attempt{addr: addressOf(udpAddr(tc.from))}
			c.holdBusyAt(att, busy)
			if got := att.busyUntil.Sub(h.clock.Now()); got != 500*time.Millisecond {
				t.Errorf("the attempt is held for %v, want the 500ms the answer asked for", got)
			}
			if got := p.busyRemaining() > 0; got != tc.holds {
				t.Errorf("the peer is held %v, want %v", got, tc.holds)
			}
		})
	}
}

// TestMonitorKnowsTheSessionsAddressByItsIndex: the session's address gives
// its interface by index, discovery by name. They are one address: it is
// still advertised, so nothing is probed and an ICD's session stays; and a
// suspect session's walk does not probe it a second time as an alternate.
func TestMonitorKnowsTheSessionsAddressByItsIndex(t *testing.T) {
	t.Parallel()
	loopback(t)
	const at = "[fe80::1%1]:5540"
	setup := func(t *testing.T) (*harness, *Peer, *exchange.Session) {
		t.Helper()
		h := newHarness(t, nil)
		s := h.secureSession(t, 0x50, udpAddr(at))
		p := h.set.Adopt(s)
		h.clock.Advance(time.Hour) // past the cooldown
		h.mdns.announceOn(t, 1, srvRR(h.qname, h.hostQ, 5540, 120), aaaaRR(h.hostQ, "fe80::1", 120))
		eventually(t, "the address", func() bool { return len(p.Service().Addresses()) == 1 })
		h.udp.drain()
		return h, p, s
	}
	t.Run("still advertised", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, p, _ := setup(t)
			r, to := failProbes(t, h, verifyAsync(context.Background(), p, ReasonAddressChange))
			if !r.ok || len(to) != 0 {
				t.Fatalf("ok %v, probed %v; want the session kept without a probe", r.ok, to)
			}
		})
	})
	t.Run("an ICD's address", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			_, p, s := setup(t)
			p.SetICDAwait(func() bool { return true })
			moved := false
			stop := s.OnRouteChanged(func(route.Route) { moved = true })
			defer stop()
			if r := waitVerify(t, verifyAsync(context.Background(), p, ReasonAddressChange)); !r.ok || moved {
				t.Fatalf("ok %v, moved %v; want the session where it is", r.ok, moved)
			}
		})
	})
	t.Run("a suspect session", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h, p, _ := setup(t)
			_, to := failProbes(t, h, verifyAsync(context.Background(), p, ReasonSessionSuspect))
			for _, a := range to {
				if a != at {
					t.Fatalf("probed %v, want %s alone", to, at)
				}
			}
		})
	})
}

// TestOperationalAddressNamesItsInterface: the peer keeps its operational
// address in discovery's spelling, wherever it came from: the store, a
// session, a session's move.
func TestOperationalAddressNamesItsInterface(t *testing.T) {
	t.Parallel()
	lo := loopback(t)
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr("[fe80::1%1]:5540")})
		if err != nil {
			t.Fatal(err)
		}
		at := func(when, want string) {
			t.Helper()
			if got := p.Descriptor().OperationalAddress.String(); got != want {
				t.Errorf("%s: %s, want %s", when, got, want)
			}
		}
		at("stored", "[fe80::1%"+lo+"]:5540")
		s := h.secureSession(t, 0x51, udpAddr("[fe80::2%1]:5540"))
		h.set.Adopt(s)
		at("a session's", "[fe80::2%"+lo+"]:5540")
		s.SetRoute(route.FromUDPAddr(udpAddr("[fe80::3%1]:5540")))
		at("a moved session's", "[fe80::3%"+lo+"]:5540")
		if _, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr("[fe80::4%1]:5540")}); err != nil {
			t.Fatal(err)
		}
		at("known already", "[fe80::4%"+lo+"]:5540")
	})
}
