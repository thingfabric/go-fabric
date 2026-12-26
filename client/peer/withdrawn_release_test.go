// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"thingfabric.dev/go-fabric/mdns"
)

const (
	addr3 = "[fd00::3]:5540"
	addr4 = "[fd00::4]:5540"
	// stagger is DefaultTiming's DelayBeforeNextAddress.
	stagger = 45 * time.Second
)

// withdrawRig is a rig507 for a peer without an operational address, so
// nothing is retained, with ips discovered and the process started.
func withdrawRig(t *testing.T, timing Timing, ips ...string) (*rig507, *Peer) {
	t.Helper()
	r := newRig507(t, func(c *Context) { c.Timing = &timing })
	p, _ := r.set.For(testAddr)
	r.discover(p, ips...)
	r.connect(p)
	return r, p
}

// discover announces ips and waits until the process has heard of them.
func (r *rig507) discover(p *Peer, ips ...string) {
	r.t.Helper()
	r.announceAddrs(r.t, ips...)
	r.heard(p, true, ips...)
}

// withdraw sends the goodbyes of ips and waits until the process has heard
// of them.
func (r *rig507) withdraw(p *Peer, ips ...string) {
	r.t.Helper()
	r.expire(r.t, ips...)
	r.heard(p, false, ips...)
}

// heard waits until discovery carries each of ips, or none of them, and the
// process has settled on it. The fake clock does not move.
func (r *rig507) heard(p *Peer, carried bool, ips ...string) {
	r.t.Helper()
	eventually(r.t, fmt.Sprintf("%v carried: %t", ips, carried), func() bool {
		return !slices.ContainsFunc(ips, func(ip string) bool {
			return advertised(p.Service().Addresses(), netip.AddrPortFrom(netip.MustParseAddr(ip), 5540)) != carried
		})
	})
	r.collect()
}

// wantStarts holds the offsets of the fresh Sigma1 to addr so far.
func (r *rig507) wantStarts(p *Peer, addr string, want ...time.Duration) {
	r.t.Helper()
	r.collect()
	if got := r.fresh(addr, 0, time.Hour); !slices.Equal(got, want) {
		r.t.Fatalf("Sigma1 to %s at %v, want %v; order: %s; %s", addr, got, want, r.order(), r.state(p))
	}
}

// firstStart moves the fake clock one instant at a time until the process
// starts an attempt at addr, and is the offset of that start.
func (r *rig507) firstStart(p *Peer, addr string) time.Duration {
	r.t.Helper()
	for r.collect(); len(r.fresh(addr, 0, time.Hour)) == 0; r.collect() {
		if _, ok := r.clock.AdvanceToNext(); !ok || r.now() > 10*time.Minute {
			r.t.Fatalf("no attempt at %s; order: %s; %s", addr, r.order(), r.state(p))
		}
	}
	return r.fresh(addr, 0, time.Hour)[0]
}

// inFlight is the number of attempts of the process.
func inFlight(p *Peer) int {
	c := process(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.candidates.attempts.Len()
}

// attemptNo is the number of the process's latest attempt.
func attemptNo(c *connection) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addrsAttempted
}

// TestWithdrawnAttemptReleasesTheStagger: the wait for the next address is
// counted from the latest start and ends when the address of that attempt is
// deleted; the address itself waits it out before it starts again, and an
// address discovery no longer carries does not start
// (BD-Matter-PeerAttemptFailAdvance).
func TestWithdrawnAttemptReleasesTheStagger(t *testing.T) {
	t.Parallel()
	for name, do := range map[string]func(t *testing.T){
		"a discovered address follows": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1", "fd00::2")
			r.advance(time.Second)
			r.withdraw(p, "fd00::1")
			r.wantStarts(p, addr2, time.Second)
		},
		"a hinted address follows": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1")
			p.HintAddresses(netip.MustParseAddrPort(addr9))
			r.advance(time.Second)
			r.wantStarts(p, addr9)
			r.withdraw(p, "fd00::1")
			r.wantStarts(p, addr9, time.Second)
		},
		"an address queued later follows": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1")
			r.withdraw(p, "fd00::1")
			r.advance(time.Second)
			r.discover(p, "fd00::2")
			r.wantStarts(p, addr2, time.Second)
		},
		"an older attempt keeps it": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1", "fd00::2", "fd00::3")
			r.advance(stagger + 10*time.Second)
			r.wantStarts(p, addr2, stagger)
			r.withdraw(p, "fd00::1")
			r.advance(stagger - 10*time.Second - time.Millisecond)
			r.wantStarts(p, addr3)
			r.advance(time.Millisecond)
			r.wantStarts(p, addr3, 2*stagger)
		},
		"the latest beside an older one": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1", "fd00::2", "fd00::3")
			r.advance(stagger + 10*time.Second)
			r.wantStarts(p, addr2, stagger)
			r.withdraw(p, "fd00::2")
			r.wantStarts(p, addr3, stagger+10*time.Second)
			if n := inFlight(p); n != 2 {
				t.Errorf("%d attempts in flight, want 2", n)
			}
		},
		"a returning address waits its own time": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1")
			r.withdraw(p, "fd00::1")
			r.advance(2 * time.Second)
			r.discover(p, "fd00::1")
			r.wantStarts(p, addr1, 0)
			r.discover(p, "fd00::2")
			r.wantStarts(p, addr2, 2*time.Second)
			r.withdraw(p, "fd00::2")
			r.advance(stagger - 2*time.Second - time.Millisecond)
			r.wantStarts(p, addr1, 0)
			r.advance(time.Millisecond)
			r.wantStarts(p, addr1, 0, stagger)
		},
		"a flapping address": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1")
			for range 10 {
				r.withdraw(p, "fd00::1")
				r.advance(time.Second)
				r.discover(p, "fd00::1")
				r.advance(time.Second)
			}
			r.wantStarts(p, addr1, 0)
			r.advance(stagger - 20*time.Second)
			r.wantStarts(p, addr1, 0, stagger)
		},
		"a flapping address that cannot be sent to": func(t *testing.T) {
			t.Helper()
			r := newRig507(t)
			p, _ := r.set.For(testAddr)
			r.udp.failFor.Store(&sendFailure{to: addr1, err: socketError(syscall.ENOBUFS)})
			r.discover(p, "fd00::1")
			r.connect(p)
			first := attemptNo(process(p))
			for range 4 {
				r.withdraw(p, "fd00::1")
				r.advance(time.Second)
				r.discover(p, "fd00::1")
				r.advance(time.Second)
			}
			if n := attemptNo(process(p)); n != first {
				t.Errorf("%d attempts began within the first one's wait, want none", n-first)
			}
			r.advance(stagger - 8*time.Second - time.Millisecond)
			if n := attemptNo(process(p)); n != first {
				t.Errorf("%d attempts began before the wait was over, want none", n-first)
			}
			r.advance(time.Millisecond)
			if n := attemptNo(process(p)); n != first+1 {
				t.Errorf("%d attempts began once the wait was over, want one", n-first)
			}
		},
		"all withdrawn at once": func(t *testing.T) {
			t.Helper()
			r, p := withdrawRig(t, Timing{}, "fd00::1", "fd00::2", "fd00::3", "fd00::4")
			r.advance(time.Second)
			r.withdraw(p, "fd00::1", "fd00::2", "fd00::3", "fd00::4")
			r.advance(2 * stagger)
			r.wantStarts(p, addr1, 0)
			for _, a := range []string{addr2, addr3, addr4} {
				r.wantStarts(p, a)
			}
		},
		"the fallback replaced": func(t *testing.T) {
			t.Helper()
			r := newRig507(t, withoutRetention)
			p, _ := r.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr9)})
			r.connect(p)
			r.wantStarts(p, addr9, 0)
			r.discover(p, "fd00::1", "fd00::2")
			r.advance(stagger - time.Millisecond)
			var began time.Duration
			if got := r.fresh(addr1, 0, time.Hour); len(got) == 1 {
				began = got[0]
			} else {
				t.Fatalf("no attempt in place of the fallback; order: %s", r.order())
			}
			r.wantStarts(p, addr2)
			r.advance(began + time.Millisecond)
			r.wantStarts(p, addr2, began+stagger)
		},
		"a retained address keeps it": func(t *testing.T) {
			t.Helper()
			r := newRig507(t)
			p := r.peer(i507Host)
			r.nodeOnly()
			r.connect(p)
			r.wantStarts(p, addr1, 0)
			r.advance(time.Second)
			r.routerOnly()
			if got := retainedOf(process(p)); len(got) != 1 || !r.attempting(p, addr1) {
				t.Fatalf("retained %v; %s", got, r.state(p))
			}
			r.advance(stagger - time.Second - time.Millisecond)
			r.wantStarts(p, routerLL)
			r.advance(time.Millisecond)
			r.wantStarts(p, routerLL, stagger)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, do)
		})
	}
}

// issue865Timing is the connection's timing after commissioning
// (controller/client/fabricops.go).
var issue865Timing = Timing{DelayBeforeNextAddress: 15 * time.Second}

// TestIssue865FirstRun replays the run in which reconnecting took 30 s: the
// first address is withdrawn after 2 s, with hinted addresses behind it; of the
// two discovered ones after it the first cannot be sent to and sleeps its error
// delay, and the second is withdrawn, here a second after it started. Only then
// a hinted address, where the node answers, has its turn.
func TestIssue865FirstRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, p := withdrawRig(t, issue865Timing, "fd00::1", "fd00::2", "fd00::3")
		r.udp.failFor.Store(&sendFailure{to: addr2, err: socketError(syscall.ENOBUFS)})
		r.advance(2 * time.Second)
		r.withdraw(p, "fd00::1")
		r.advance(5 * time.Millisecond)
		p.HintAddresses(netip.MustParseAddrPort(addr9), netip.MustParseAddrPort(addr4))
		r.advance(r.firstStart(p, addr3) + time.Second - r.now())
		if !r.attempting(p, addr2) {
			t.Fatalf("the address that cannot be sent to is not kept; %s", r.state(p))
		}
		r.withdraw(p, "fd00::3")
		at := r.firstStart(p, addr9)
		t.Logf("the hinted address began at %v; order: %s", at, r.order())
		if want := 3 * time.Second; at != want {
			t.Errorf("the hinted address began at %v, want %v", at, want)
		}
	})
}

// TestIssue865SecondRun replays the run in which reconnecting took 15 s: the
// one discovered address, link-local on a tunnel interface, is withdrawn 943 ms
// after its attempt started, and the reconnect probe hints two addresses at
// 2.115 s.
func TestIssue865SecondRun(t *testing.T) {
	t.Parallel()
	const withdrawn, hinted = 943 * time.Millisecond, 2115 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		r := newRig507(t, func(c *Context) { c.Timing = &issue865Timing })
		p, _ := r.set.For(testAddr)
		zoned := netip.MustParseAddr("fe80::7").WithZone(loopback(t))
		onInterface := func(rrs ...dns.RR) {
			b, err := (&dns.Msg{MsgHdr: dns.MsgHdr{Response: true}, Answer: rrs}).Pack()
			if err != nil {
				t.Fatal(err)
			}
			r.mdns.out <- mdns.QueryResponse{Msg: b, IfIndex: 1}
		}
		onInterface(srvRR(r.qname, r.hostQ, 5540, 120), txtRR(r.qname, 120, "SII=800", "SAI=300"), aaaaRR(r.hostQ, "fe80::7", 120))
		r.heard(p, true, zoned.String())
		r.connect(p)
		link := netip.AddrPortFrom(zoned, 5540).String()
		r.wantStarts(p, link, 0)
		r.advance(withdrawn)
		onInterface(aaaaRR(r.hostQ, "fe80::7", 0))
		r.heard(p, false, zoned.String())
		r.advance(hinted - withdrawn)
		p.HintAddresses(netip.MustParseAddrPort(addr1), netip.MustParseAddrPort(addr2))
		at := r.firstStart(p, addr1)
		t.Logf("the hinted address began at %v; order: %s", at, r.order())
		if at != hinted {
			t.Errorf("the hinted address began at %v, want %v", at, hinted)
		}
		if got := r.fresh(addr2, 0, time.Hour); len(got) != 0 {
			t.Errorf("the second hinted address began at %v too, want it to wait for the first", got)
		}
	})
}

// bareConnection is a connection process of p of which nothing runs: its
// scheduler starts with the test, and no change stream is read.
func bareConnection(t *testing.T, p *Peer) *connection {
	t.Helper()
	c := &connection{p: p, timing: DefaultTiming(), wake: make(chan struct{}, 1), refall: make(chan struct{}, 1)}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	t.Cleanup(func() { c.cancel(); c.workers.Wait() })
	return c
}

// TestAnAddressOnItsWayOutDoesNotStart: a queued address that discovery does
// not carry is passed over until it does again, also when the change stream says
// nothing of it; one that needs no advertising starts, and a passed-over address
// uses up no exemption.
func TestAnAddressOnItsWayOutDoesNotStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig507(t)
		p, _ := r.set.For(testAddr)
		c := bareConnection(t, p)
		gone, hint := addressOf(udpAddr(addr1)), addressOf(udpAddr(addr2))
		c.mu.Lock()
		c.pendingAddLocked(target{addr: gone})
		c.pendingAddLocked(target{addr: hint})
		c.candidates.note(hint.AddrPort(), func(k *candidate) { k.hint = hintActive })
		c.mu.Unlock()
		c.goWork(c.scheduleAttempts)
		r.collect()
		if got := r.order(); got != "0s "+addr2+"; " {
			t.Fatalf("started %q, want the hinted address alone", got)
		}
		c.mu.Lock()
		if c.hintBesideLocked(nil) {
			t.Error("the hint exemption is for an address that may not start")
		}
		c.mu.Unlock()
		r.advance(2 * stagger)
		if got := r.fresh(addr1, 0, time.Hour); len(got) != 0 {
			t.Fatalf("an address discovery does not carry started at %v", got)
		}
		r.announceAddrs(t, "fd00::1")
		eventually(t, "the address", func() bool { return len(p.Service().Addresses()) == 1 })
		r.collect()
		if got := r.fresh(addr1, 0, time.Hour); !slices.Equal(got, []time.Duration{2 * stagger}) {
			t.Fatalf("advertised again, the address started at %v, want at once", got)
		}
	})
}

// TestAnAttemptReleasesTheStaggerOnce: an attempt that fails while its address
// is deleted lets one address start, not two.
func TestAnAttemptReleasesTheStaggerOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, p := withdrawRig(t, Timing{}, "fd00::1", "fd00::2", "fd00::3")
		c := process(p)
		withdrawn := attemptAt(c, addr1)
		r.withdraw(p, "fd00::1")
		r.wantStarts(p, addr2, 0)
		// The failure had been judged, and waited for the lock.
		c.advanceAfterFailure(withdrawn)
		r.wantStarts(p, addr3)
		c.advanceAfterFailure(attemptAt(c, addr2))
		r.wantStarts(p, addr3, 0)
	})
}

// TestNoAttemptBesideASession: the scheduler ends once an attempt has a
// session, before the process does.
func TestNoAttemptBesideASession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig507(t)
		p, _ := r.set.For(testAddr)
		r.announceAddrs(t, "fd00::1")
		eventually(t, "the address", func() bool { return len(p.Service().Addresses()) == 1 })
		c := bareConnection(t, p)
		c.session = r.secureSession(t, 0x54, udpAddr(addr2))
		c.mu.Lock()
		c.pendingAddLocked(target{addr: addressOf(udpAddr(addr1))})
		c.mu.Unlock()
		ended := false
		c.goWork(func() { c.scheduleAttempts(); ended = true })
		r.collect()
		if len(r.sent) != 0 || !ended {
			t.Errorf("started %q, the scheduler ended: %t; want nothing and true", r.order(), ended)
		}
	})
}

// TestDeletedAddressesLeaveNoTimes: the time an address may return at is
// forgotten once it is over.
func TestDeletedAddressesLeaveNoTimes(t *testing.T) {
	t.Parallel()
	var known candidates
	now := time.Unix(1000, 0)
	for i := range 10 {
		ap := netip.AddrPortFrom(netip.MustParseAddr("fd00::1"), uint16(i+1)) //nolint:gosec // ten ports
		known.returnAt(ap, now.Add(stagger), now)
		now = now.Add(stagger)
	}
	if n := known.known.Len(); n != 1 {
		t.Errorf("%d addresses known, want the last alone", n)
	}
}
