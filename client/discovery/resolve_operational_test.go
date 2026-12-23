// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// resolveAddrs is [Names.ResolveOperational] of the test's operational
// instance, its addresses as socket addresses.
func resolveAddrs(ctx context.Context, n *Names) ([]*net.UDPAddr, error) {
	inst, err := n.ResolveOperational(ctx, opCFID, datatype.NodeID(opNode))
	if err != nil {
		return nil, err
	}
	addrs := make([]*net.UDPAddr, len(inst.Addresses))
	for i, a := range inst.Addresses {
		addrs[i] = a.UDPAddr()
	}
	return addrs, nil
}

// TestResolveOperational_AnswersTheSRVTargetsAddresses: the port answers
// with the SRV target's addresses as socket addresses, most desirable
// first; the resolution's view is closed when it returns and the cache
// stays open.
func TestResolveOperational_AnswersTheSRVTargetsAddresses(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	respond(t, conn, func(q mdns.DNSMessage) []dns.RR {
		if hasQuestion(q, opQ, mdns.DNSTypeSRV) {
			return []dns.RR{
				srvRR(opQ, "ctrl.local", 5540, 120, true),
				aRR("ctrl.local", "192.168.1.20", 120, true),
				aaaaRR("ctrl.local", "fd00::20", 120, true),
			}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	addrs, err := resolveAddrs(ctx, n)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(addrs))
	for i, a := range addrs {
		got[i] = a.String()
	}
	if want := "[fd00::20]:5540 192.168.1.20:5540"; strings.Join(got, " ") != want {
		t.Fatalf("addresses %v, want %s", got, want)
	}
	inTurn(t, n, func() {
		if len(n.solicitor.discovering) != 0 {
			t.Errorf("discoveries left running: %d", len(n.solicitor.discovering))
		}
	})
	if !n.Has(opQ) {
		t.Fatal("the cache dropped the resolved name")
	}
}

// TestResolveOperational_EndsWithItsContext: a peer that never answers
// ends the resolution with the context's error.
func TestResolveOperational_EndsWithItsContext(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := resolveAddrs(ctx, n); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the context's deadline", err)
	}
}

// TestResolveOperational_OnAClosedCache: a closed cache answers
// [ErrClosed].
func TestResolveOperational_OnAClosedCache(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	_ = n.Close()
	if _, err := resolveAddrs(t.Context(), n); !errors.Is(err, ErrClosed) {
		t.Fatalf("err %v, want ErrClosed", err)
	}
}

// TestResolveOperational_ZonesLinkLocalByInterface: a link-local address
// reaches the port bound to the interface its AAAA arrived on, as a
// socket address a send can use (the deleted mdns resolver's
// TestResolution_ZonesLinkLocalByInterface, held at the port).
func TestResolveOperational_ZonesLinkLocalByInterface(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	resolved := make(chan []*net.UDPAddr, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		addrs, err := resolveAddrs(ctx, n)
		if err != nil {
			t.Error(err)
		}
		resolved <- addrs
	}()
	waitFor(t, func() bool { return asked(t, conn, opQ, mdns.DNSTypeSRV) })
	deliver(t, n, 7, []dns.RR{srvRR(opQ, "ctrl.local", 5540, 120, true)}, aaaaRR("ctrl.local", "fe80::1", 120, true))
	addrs := <-resolved
	if len(addrs) != 1 || addrs[0].Zone != "eth7" || addrs[0].String() != "[fe80::1%eth7]:5540" {
		t.Fatalf("addresses %v, want [fe80::1%%eth7]:5540", addrs)
	}
}

// TestResolveOperational_KnownAddressesAnswerAtOnce: a second resolution
// of a peer whose address is cached and unchanged returns that address at
// once, as matter.js's address stream starts with the known set
// (IpService.ts:151-170 at effbe2151) — it does not wait for a new
// address, which an unchanged answer never brings (IpService.ts:318-320).
func TestResolveOperational_KnownAddressesAnswerAtOnce(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	respond(t, conn, func(q mdns.DNSMessage) []dns.RR {
		if hasQuestion(q, opQ, mdns.DNSTypeSRV) {
			return []dns.RR{srvRR(opQ, "ctrl.local", 5540, 120, true), aRR("ctrl.local", "192.168.1.20", 120, true)}
		}
		return nil
	})
	for i := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		addrs, err := resolveAddrs(ctx, n)
		cancel()
		if err != nil {
			t.Fatalf("resolution %d: %v", i+1, err)
		}
		if len(addrs) != 1 || addrs[0].String() != "192.168.1.20:5540" {
			t.Fatalf("resolution %d: addresses %v, want 192.168.1.20:5540", i+1, addrs)
		}
	}
	inTurn(t, n, func() {
		if len(n.solicitor.discovering) != 0 {
			t.Errorf("discoveries left running: %d", len(n.solicitor.discovering))
		}
	})
}

// TestResolveOperational_WithoutAnAddressWaitsForTheAnswer: with no
// address cached the port resolves and returns once the answer arrives.
func TestResolveOperational_WithoutAnAddressWaitsForTheAnswer(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	type res struct {
		addrs []*net.UDPAddr
		err   error
	}
	done := make(chan res, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		a, err := resolveAddrs(ctx, n)
		done <- res{a, err}
	}()
	waitFor(t, func() bool { return asked(t, conn, opQ, mdns.DNSTypeSRV) })
	select {
	case r := <-done:
		t.Fatalf("returned before an answer: %+v", r)
	default:
	}
	deliver(t, n, 0, []dns.RR{srvRR(opQ, "ctrl.local", 5540, 120, true)}, aaaaRR("ctrl.local", "fd00::20", 120, true))
	r := <-done
	if r.err != nil || len(r.addrs) != 1 || r.addrs[0].String() != "[fd00::20]:5540" {
		t.Fatalf("ResolveOperational = %v, %v", r.addrs, r.err)
	}
}

// TestResolveOperational_ExpiredAddressIsResolvedAgain: an address whose
// record expired is no longer known, so the port resolves again.
func TestResolveOperational_ExpiredAddressIsResolvedAgain(t *testing.T) {
	t.Parallel()
	n, conn, clk := testNames(t)
	deliver(t, n, 0, []dns.RR{srvRR(opQ, "ctrl.local", 5540, 4500, true)}, aRR("ctrl.local", "192.0.2.1", 1, true))
	clk.advance(n, 30*time.Second)
	done := make(chan []*net.UDPAddr, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		a, err := resolveAddrs(ctx, n)
		if err != nil {
			t.Error(err)
		}
		done <- a
	}()
	waitFor(t, func() bool { return asked(t, conn, "ctrl.local", mdns.DNSTypeA) })
	deliver(t, n, 0, nil, aRR("ctrl.local", "192.0.2.2", 120, true))
	if a := <-done; len(a) != 1 || a[0].String() != "192.0.2.2:5540" {
		t.Fatalf("addresses %v, want 192.0.2.2:5540", a)
	}
}

// TestResolveOperational_EndsWhenCancelled: a resolution without a cached
// address ends with its context's cancellation.
func TestResolveOperational_EndsWhenCancelled(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := resolveAddrs(ctx, n)
		done <- err
	}()
	waitFor(t, func() bool { return asked(t, conn, opQ, mdns.DNSTypeSRV) })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
}

// TestResolveOperational_ReturnsTheTXTWithTheAddresses: the resolution
// returns the instance's TXT parameters with its addresses — on the
// resolution that waited for the answer and on the one the cache answered
// at once — so the node can take the SII, SAI and SAT the peer states as
// its MRP intervals (matter.js packages/protocol/src/peer/Peer.ts:303-305
// at effbe2151).
func TestResolveOperational_ReturnsTheTXTWithTheAddresses(t *testing.T) {
	t.Parallel()
	n, conn, _ := testNames(t)
	respond(t, conn, func(q mdns.DNSMessage) []dns.RR {
		if hasQuestion(q, opQ, mdns.DNSTypeSRV) {
			return []dns.RR{
				srvRR(opQ, "ctrl.local", 5540, 120, true),
				txtRR(opQ, 120, true, "SII=5000", "SAI=1000", "SAT=2000"),
				aRR("ctrl.local", "192.168.1.20", 120, true),
			}
		}
		return nil
	})
	for i := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		inst, err := n.ResolveOperational(ctx, opCFID, datatype.NodeID(opNode))
		cancel()
		if err != nil {
			t.Fatalf("resolution %d: %v", i+1, err)
		}
		if len(inst.Addresses) != 1 || inst.Addresses[0].UDPAddr().String() != "192.168.1.20:5540" {
			t.Fatalf("resolution %d: addresses %v, want 192.168.1.20:5540", i+1, inst.Addresses)
		}
		if inst.TXT.SII == nil || *inst.TXT.SII != 5*time.Second || inst.TXT.SAI == nil || *inst.TXT.SAI != time.Second || inst.TXT.SAT == nil || *inst.TXT.SAT != 2*time.Second {
			t.Fatalf("resolution %d: TXT %+v, want SII 5s SAI 1s SAT 2s", i+1, inst.TXT)
		}
	}
}
