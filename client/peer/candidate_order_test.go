// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"net"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
)

// Which address a connection process attempts, in which order, and what
// ends the attempts beside it.

// marked is the address the process has marked as its fallback, "" for
// none.
func marked(c *connection) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.candidates.fallback() == nil {
		return ""
	}
	return c.candidates.fallback().String()
}

// started waits until the process attempts addr and returns the attempt.
func started(t *testing.T, p *Peer, addr string) *attempt {
	t.Helper()
	var att *attempt
	eventually(t, "an attempt at "+addr, func() bool {
		if c := process(p); c != nil {
			att = attemptAt(c, addr)
		}
		return att != nil
	})
	return att
}

// TestConnectionEqualCandidatesStartInQueueOrder: of the addresses the
// desirability order does not tell apart, the one queued first starts
// first.
func TestConnectionEqualCandidatesStartInQueueOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.For(testAddr)
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		// The first is attempted at once; the others wait for the stagger, in
		// an order neither their numbers nor their count gives.
		for _, ip := range []string{"fd00::5", "fd00::3", "fd00::4", "fd00::1", "fd00::2"} {
			h.announceAddrs(t, ip)
			synctest.Wait()
		}
		c := process(p)
		for i, want := range []string{"[fd00::5]:5540", "[fd00::3]:5540", "[fd00::4]:5540", addr1, addr2} {
			if i > 0 {
				h.clock.Advance(DefaultTiming().DelayBeforeNextAddress)
			}
			h.sigma1(t, want)
			synctest.Wait()
			if att := attemptAt(c, want); att == nil || att.addrNo != i+1 {
				t.Fatalf("attempt %d is not at %s", i+1, want)
			}
		}
	})
}

// TestConnectionFallbackKeepsRunningUnmarkedBesideFirstDiscovered: the
// first discovered address that starts while only the fallback is attempted
// takes the mark from it and leaves its attempt alone. The fallback is let
// go before the new attempt is registered (as matter.js does,
// packages/protocol/src/peer/PeerConnection.ts:479-494 before :417), and an
// operational address nothing else is attempted beside is kept; registered
// first, the new attempt would count as that something and end the
// fallback's.
func TestConnectionFallbackKeepsRunningUnmarkedBesideFirstDiscovered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, func(c *Context) {
			withoutRetention(c)
			// The stagger ends before the fallback would be retired.
			c.Timing.DelayBeforeNextAddress = 5 * time.Second
		})
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr9)})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		fallback := started(t, p, addr9)
		c := process(p)
		if got := marked(c); got != addr9 {
			t.Fatalf("the fallback is %q, want %s", got, addr9)
		}
		h.announceAddrs(t, "fd00::1")
		synctest.Wait()
		h.clock.Advance(5 * time.Second)
		started(t, p, addr1)
		if got := marked(c); got != "" {
			t.Fatalf("%s is still marked as fallback", got)
		}
		// Past the retirement of a fallback, which no longer concerns it.
		h.clock.Advance(DefaultTiming().AddressChangeStabilizationDelay)
		synctest.Wait()
		if attemptAt(c, addr9) != fallback || fallback.ctx.Err() != nil {
			t.Fatal("the attempt at the operational address ended when the discovered address started")
		}
	})
}

// TestConnectionSuccessCancelsEveryOtherAttempt: the session of one attempt
// ends the process, every other attempt with it, and is what Connect
// returns.
func TestConnectionSuccessCancelsEveryOtherAttempt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.For(testAddr)
		h.announceAddrs(t, "fd00::1", "fd00::2")
		eventually(t, "the addresses", func() bool { return len(p.Service().Addresses()) == 2 })
		res := connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		first := started(t, p, addr1)
		h.clock.waitTimer(t, DefaultTiming().DelayBeforeNextAddress)
		h.clock.Advance(DefaultTiming().DelayBeforeNextAddress)
		second := started(t, p, addr2)
		c := process(p)
		s := h.secureSession(t, 0x0301, udpAddr(addr2))
		c.adopt(s)
		if r := waitResult(t, res); r.err != nil || r.s != s {
			t.Fatalf("Connect = %v, %v, want the session", r.s, r.err)
		}
		<-c.done
		if first.ctx.Err() == nil || second.ctx.Err() == nil {
			t.Fatal("an attempt outlived the process")
		}
		if process(p) != nil {
			t.Fatal("the process outlived its session")
		}
	})
}

// TestConnectionWithdrawnOperationalAddressBecomesFallback: discovery
// withdraws the operational address. Alone, its attempt goes on as the
// fallback; beside an attempt at another address, it ends.
func TestConnectionWithdrawnOperationalAddressBecomesFallback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		other bool
	}{
		{"alone", false},
		{"beside another attempt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, withoutRetention)
				p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
				h.announceAddrs(t, "fd00::1")
				eventually(t, "the address", func() bool { return len(p.Service().Addresses()) == 1 })
				connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
				op := started(t, p, addr1)
				c := process(p)
				if tc.other {
					h.announceAddrs(t, "fd00::1", "fd00::2")
					synctest.Wait()
					h.clock.Advance(DefaultTiming().DelayBeforeNextAddress)
					started(t, p, addr2)
				}
				before := len(p.Service().Addresses())
				h.expire(t, "fd00::1")
				eventually(t, "the withdrawal", func() bool { return len(p.Service().Addresses()) == before-1 })
				synctest.Wait()
				kept := attemptAt(c, addr1) == op && op.ctx.Err() == nil
				if kept == tc.other || (marked(c) == addr1) == tc.other {
					t.Fatalf("the attempt goes on %v, the fallback is %q", kept, marked(c))
				}
				p.Close(context.Background())
			})
		})
	}
}

// TestConnectionKickRestartsEarliestRegisteredAttempt: of two attempts a
// kick could restart, it restarts the one whose exchange began first. The
// restart cooldown is the process's, so only the first asked restarts, and
// matter.js asks in the order its attempts registered
// (packages/general/src/util/Observable.ts:200, :261 and
// packages/protocol/src/peer/PeerConnection.ts:623-649 at effbe2151).
func TestConnectionKickRestartsEarliestRegisteredAttempt(t *testing.T) {
	t.Parallel()
	for round := range 4 { // an order by chance would have to hold each time
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, func(c *Context) { c.Timing = &Timing{DelayBeforeNextAddress: time.Second} })
				p, _ := h.set.For(testAddr)
				h.announceAddrs(t, "fd00::1", "fd00::2")
				eventually(t, "the addresses", func() bool { return len(p.Service().Addresses()) == 2 })
				connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
				first := started(t, p, addr1)
				synctest.Wait()
				h.clock.Advance(time.Second)
				second := started(t, p, addr2)
				synctest.Wait()
				x1, x2 := first.exchange.Load(), second.exchange.Load()
				for range 120 {
					if kickOpen(x1) && kickOpen(x2) {
						break
					}
					h.clock.Advance(time.Second)
					synctest.Wait()
				}
				if !kickOpen(x1) || !kickOpen(x2) || first.exchange.Load() != x1 || second.exchange.Load() != x2 {
					t.Fatal("precondition: both attempts could restart")
				}
				p.Kick()
				synctest.Wait()
				if first.exchange.Load() == x1 {
					t.Error("the attempt that began first was not restarted")
				}
				if second.exchange.Load() != x2 {
					t.Error("the attempt that began second was restarted")
				}
			})
		})
	}
}

// TestKickAsksTheTriesInTheOrderTheyBegan: also a try that follows one that
// ended comes behind those in progress.
func TestKickAsksTheTriesInTheOrderTheyBegan(t *testing.T) {
	t.Parallel()
	h, c, _ := kickRecorder(t)
	c.kicks.Clear()
	var asked []int
	atts := make([]*attempt, 12)
	begin := func(i int) { c.kicks.Set(atts[i], func(kickOrigin) { asked = append(asked, i) }) }
	for i := range atts {
		atts[i] = &attempt{}
		begin(i)
	}
	c.kicks.Delete(atts[3])
	begin(3)
	h.clock.Advance(time.Minute)
	c.kick(kickConnect)
	if want := []int{0, 1, 2, 4, 5, 6, 7, 8, 9, 10, 11, 3}; !slices.Equal(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
}

// TestConnectionOneAddressWhateverItsZoneIsSpelled: the stored operational
// address spells its zone as the interface's index, discovery as its name.
// They are one address: discovery promotes the fallback's attempt and does
// not start a second one at the same place.
func TestConnectionOneAddressWhateverItsZoneIsSpelled(t *testing.T) {
	t.Parallel()
	ifi, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatalf("the loopback interface: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr("[fe80::1%1]:5540")})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		synctest.Wait()
		c := process(p)
		if marked(c) == "" {
			t.Fatal("precondition: no fallback")
		}
		h.mdns.announceOn(t, 1, srvRR(h.qname, h.hostQ, 5540, 120), aaaaRR(h.hostQ, "fe80::1", 120))
		eventually(t, "the discovered address", func() bool { return len(p.Service().Addresses()) == 1 })
		synctest.Wait()
		if got := marked(c); got != "" {
			t.Errorf("the discovered address %s is still marked as fallback", got)
		}
		h.clock.Advance(DefaultTiming().DelayBeforeNextAddress)
		synctest.Wait()
		c.mu.Lock()
		defer c.mu.Unlock()
		if n := c.candidates.attempts.Len() + c.candidates.queue.Len(); n != 1 {
			t.Errorf("%d attempts and pending addresses at one address of %s", n, ifi.Name)
		}
	})
}

// TestConnectionTwoInterfacesTwoAddresses: one link-local address on two
// interfaces is two addresses, of two nodes perhaps: withdrawing the one
// leaves the other alone, and the operational address on one interface is
// not kept for the other's sake.
func TestConnectionTwoInterfacesTwoAddresses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, withoutRetention)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr("[fe80::1%one]:5540")})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		started(t, p, "[fe80::1%one]:5540")
		c := process(p)
		other := addressOf(udpAddr("[fe80::1%two]:5540"))
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.keptAsFallbackLocked(other, false) {
			t.Error("the address on another interface counts as the operational one")
		}
		if advertised([]discovery.Address{other}, c.candidates.fallback().AddrPort()) {
			t.Error("the address on another interface advertises the operational one")
		}
	})
}

// TestConnectionSecondSessionIsNotAdopted: two attempts establish a session
// before either learns of the other's. The first one's is the process's and
// the peer's; the second is closed.
func TestConnectionSecondSessionIsNotAdopted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		res := connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		started(t, p, addr1)
		c := process(p)
		first, second := h.secureSession(t, 0x0401, udpAddr(addr1)), h.secureSession(t, 0x0402, udpAddr(addr2))
		c.adopt(first)
		c.adopt(second)
		if r := waitResult(t, res); r.err != nil || r.s != first {
			t.Fatalf("Connect = %v, %v, want the first session", r.s, r.err)
		}
		if first.IsClosed() || !second.IsClosed() {
			t.Errorf("first closed %v, second closed %v", first.IsClosed(), second.IsClosed())
		}
		if got := p.Sessions(); len(got) != 1 || got[0] != first {
			t.Errorf("the peer holds %d sessions, want the first alone", len(got))
		}
		if got := p.Descriptor().OperationalAddress.String(); got != addr1 {
			t.Errorf("the operational address is %s, want the first session's %s", got, addr1)
		}
		if h.set.Initiated(second) {
			t.Error("the second session counts as one of the set's")
		}
	})
}
