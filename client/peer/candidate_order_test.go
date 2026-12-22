// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// Which address a connection process attempts, in which order, and what
// ends the attempts beside it.

// marked is the address the process has marked as its fallback, "" for
// none.
func marked(c *connection) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fallback == nil {
		return ""
	}
	return c.fallback.String()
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
