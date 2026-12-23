// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestProvenHostLearnedFromDiscovery: a session made from the stored
// address before discovery resolved proves no host; when discovery then
// names the target that owns the operational address, that target becomes
// the proven host, saved with the descriptor, and the next reconnect starts
// at its address although another target's ranks first in the parity
// order (issue 488).
func TestProvenHostLearnedFromDiscovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var updates atomic.Int32
		h := newHarness(t, nil)
		onEveryUpdate(h.set, func() { updates.Add(1) })
		p, _ := h.set.For(testAddr)
		s := h.secureSession(t, 0x51, udpAddr(addr1))
		if h.set.Adopt(s) != p {
			t.Fatal("the session's peer")
		}
		eventually(t, "the saved address", func() bool { return updates.Load() > 0 })
		if got := p.Descriptor().OperationalHost; got != "" {
			t.Fatalf("OperationalHost = %q before discovery", got)
		}
		saved := updates.Load()
		h.announceTwoHosts(t)
		eventually(t, "the learned host", func() bool { return p.Descriptor().OperationalHost == h.hostQ })
		eventually(t, "the saved host", func() bool {
			ds, _ := h.store.LoadPeers(context.Background(), testAddr.FabricIndex)
			return updates.Load() > saved && len(ds) == 1 && ds[0].OperationalHost == h.hostQ
		})
		s.Close()
		eventually(t, "the session to go", func() bool { return !p.HasSession() })
		began := h.clock.Now()
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		if d := h.clock.Now().Sub(began); d != 0 {
			t.Fatalf("the proven host's address began after %v", d)
		}
	})
}

// TestProvenHostAbsentTriesTheOperationalAddressFirst: the proven host is
// known, but the discovered addresses are only another target's — the
// node's SRV left the cache for the router's cache-flush answer. The
// reconnect starts at the last operational address; the router's address
// follows DelayBeforeNextAddress later, not before. The proven host's
// address arriving meanwhile at the operational address is the running
// attempt: none is started a second time (issue 488).
func TestProvenHostAbsentTriesTheOperationalAddressFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1), OperationalHost: "node1234.local"})
		if err != nil {
			t.Fatal(err)
		}
		h.mdns.announce(t, srvRR(h.qname, routerHostQ, 5540, 120), aaaaRR(routerHostQ, "fe80::1", 120))
		eventually(t, "the router's address", func() bool { return len(p.Service().Addresses()) == 1 })
		began := h.clock.Now()
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		if d := h.clock.Now().Sub(began); d != 0 {
			t.Fatalf("the operational address began after %v", d)
		}
		c := process(p)
		key := attemptKey{ap: addressOf(udpAddr(addr1)).AddrPort()}
		var first *attempt
		eventually(t, "the operational address's attempt", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			first, _ = c.candidates.attempts.Get(key)
			return first != nil
		})
		h.clock.waitTimer(t, 45*time.Second)
		h.clock.Advance(10 * time.Second)
		h.mdns.announce(t, srvRR(h.qname, h.hostQ, 5540, 120), aaaaRR(h.hostQ, "fd00::1", 120))
		eventually(t, "the proven host's address", func() bool { return len(p.Service().Addresses()) == 2 })
		h.noSigma1(t, routerLL)
		h.clock.Advance(35*time.Second - time.Millisecond)
		h.noSigma1(t, routerLL)
		c.mu.Lock()
		same, n := attemptUnder(c, key) == first, c.candidates.attempts.Len()
		c.mu.Unlock()
		if !same || n != 1 {
			t.Fatalf("attempts %d, the first kept %v: want the operational address's attempt alone", n, same)
		}
		h.clock.Advance(time.Millisecond)
		h.sigma1(t, routerLL)
		c.mu.Lock()
		same = attemptUnder(c, key) == first
		c.mu.Unlock()
		if !same {
			t.Fatal("the operational address's attempt did not continue")
		}
	})
}

// TestProvenHostNewAddressFirst: a proven host advertised with a new
// address only is tried there first; the old operational address is not
// attempted — a genuine address change costs nothing (issue 488).
func TestProvenHostNewAddressFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr9), OperationalHost: "node1234.local"})
		if err != nil {
			t.Fatal(err)
		}
		h.announceTwoHosts(t)
		eventually(t, "the addresses", func() bool { return len(p.Service().Addresses()) == 2 })
		began := h.clock.Now()
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		if d := h.clock.Now().Sub(began); d != 0 {
			t.Fatalf("the new address began after %v", d)
		}
		// The router's address follows, outside or after the stagger
		// (the service may deliver it first, then the proven host's
		// preempts); the old operational address never.
		for range 6 {
			h.clock.Advance(30 * time.Second)
			h.noSigma1(t, addr9)
		}
	})
}

// TestProvenHostAbsentFallbackNotRetired: a change of the other target's
// record while the proven host is absent does not retire the fallback —
// after AddressChangeStabilizationDelay the attempt at the operational
// address still runs (fallbackSuperseded; matter.js retires it,
// PeerConnection.ts:274-313, issue 488).
func TestProvenHostAbsentFallbackNotRetired(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1), OperationalHost: "node1234.local"})
		if err != nil {
			t.Fatal(err)
		}
		h.mdns.announce(t, srvRR(h.qname, routerHostQ, 5540, 120), aaaaRR(routerHostQ, "fe80::1", 120))
		eventually(t, "the router's address", func() bool { return len(p.Service().Addresses()) == 1 })
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		c := process(p)
		key := attemptKey{ap: addressOf(udpAddr(addr1)).AddrPort()}
		var first *attempt
		eventually(t, "the operational address's attempt", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			first, _ = c.candidates.attempts.Get(key)
			return first != nil
		})
		h.clock.Advance(time.Second)
		h.mdns.announce(t, aaaaRR(routerHostQ, "fe80::2", 120))
		eventually(t, "the router's second address", func() bool { return len(p.Service().Addresses()) == 2 })
		synctest.Wait()
		h.clock.Advance(DefaultTiming().AddressChangeStabilizationDelay + time.Second)
		synctest.Wait()
		c.mu.Lock()
		same, fb := attemptUnder(c, key) == first, c.candidates.fallback() != nil
		c.mu.Unlock()
		if !same || !fb {
			t.Fatalf("the operational address's attempt kept %v, still the fallback %v: want both", same, fb)
		}
	})
}

// TestShiftRanksTheFallbackFirst: with the proven host absent, the
// fallback ranks ahead of the other target's link-local address, which the
// desirability order ranks first; without the fallback mark the
// desirability order stands.
func TestShiftRanksTheFallbackFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1), OperationalHost: "node1234.local"})
		if err != nil {
			t.Fatal(err)
		}
		h.mdns.announce(t, srvRR(h.qname, routerHostQ, 5540, 120), aaaaRR(routerHostQ, "fe80::1", 120))
		eventually(t, "the router's address", func() bool { return len(p.Service().Addresses()) == 1 })
		discovered := p.Service().Addresses()
		fb := addressOf(udpAddr(addr1))
		for _, marked := range []bool{true, false} {
			c := &connection{p: p, wake: make(chan struct{}, 1)}
			c.candidates.queue.Set(attemptKey{ap: discovered[0].AddrPort()}, discovered[0])
			c.candidates.queue.Set(attemptKey{ap: fb.AddrPort()}, fb)
			want := routerLL
			if marked {
				c.candidates.setFallback(&fb)
				want = addr1
			}
			c.mu.Lock()
			got, _ := c.shiftLocked(discovered)
			c.mu.Unlock()
			if got.addr.String() != want {
				t.Fatalf("fallback marked %v: shifted %v, want %s", marked, got.addr, want)
			}
		}
	})
}
