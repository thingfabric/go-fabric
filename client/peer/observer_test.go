// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
)

// TestObserve: a peer's observers see its sessions come and go, in
// registration order, after the set's disconnected observers
// (NetworkClient.ts:81-83, Peer.ts:264-266, PeerSet.ts:95-102); stop
// removes one.
func TestObserve(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		note := func(s string) {
			mu.Lock()
			seen = append(seen, s)
			mu.Unlock()
		}
		h := newHarness(t, nil)
		h.set.OnDisconnected(func(*Peer) { note("set disconnected") })
		s1 := h.secureSession(t, 0x10, udpAddr("[fd00::1]:5540"))
		p := h.set.Adopt(s1)
		stopAdded := p.OnSessionAdded(func(*exchange.Session) { note("a added") })
		stopDeleted := p.OnSessionDeleted(func(*exchange.Session) { note("a deleted") })
		stopA := func() { stopAdded(); stopDeleted() }
		p.OnSessionAdded(func(*exchange.Session) { note("b added") })
		p.OnSessionDeleted(func(*exchange.Session) { note("b deleted") })
		p.OnSessionAdded(nil)
		s2 := h.secureSession(t, 0x11, udpAddr("[fd00::2]:5540"))
		h.set.Adopt(s2)
		s2.Close()
		// The session leaves the peer's list under its lock and the
		// observers hear of it after the lock: wait for both observers'
		// notification, not for the list. Waiting for the list let stopA
		// run before "a deleted", or s1's close overtake s2's notification
		// (TestObserve -race flake, 12 in 600 before).
		eventually(t, "the session to leave", func() bool { return len(p.Sessions()) == 1 })
		eventually(t, "the observers to hear of the session leaving", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(seen) >= 4
		})
		stopA()
		s1.Close()
		want := []string{"a added", "b added", "a deleted", "b deleted", "set disconnected", "b deleted"}
		// The session leaves the peer under its lock and the observers hear of
		// it after the lock: wait for the notification, not for the list.
		eventually(t, "the last session's observers", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(seen) >= len(want)
		})
		mu.Lock()
		defer mu.Unlock()
		if len(seen) != len(want) {
			t.Fatalf("seen %v, want %v", seen, want)
		}
		for i := range want {
			if seen[i] != want[i] {
				t.Fatalf("seen %v, want %v", seen, want)
			}
		}
	})
}

// TestObserveEstablishmentUnresponsive: every observer learns of an
// unresponsive establishment, in registration order (Peer.ts:197-205,
// InitialContactSchedule.ts:171-176).
func TestObserveEstablishmentUnresponsive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var first, observed atomic.Int32
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		p.OnEstablishmentUnresponsive(func() { first.Add(1) })
		p.OnEstablishmentUnresponsive(func() {
			if first.Load() == 1 {
				observed.Add(1)
			}
		})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		for range 40 {
			h.clock.Advance(10 * time.Second)
			if observed.Load() > 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		eventually(t, "the observer", func() bool { return observed.Load() == 1 })
	})
}

// TestEventsReachEveryObserverOnce: the three events once delivered over
// two paths — a session added, a descriptor saved, an unresponsive
// establishment — reach each of two observers of the peer (the module's
// and a host's beside it) exactly once per occurrence, and a panicking
// observer keeps neither from them.
func TestEventsReachEveryObserverOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		type counts struct{ added, updated, unresponsive atomic.Int32 }
		var module, host counts
		h := newHarness(t, nil)
		h.set.OnPeerAdded(func(p *Peer) {
			p.OnSessionAdded(func(*exchange.Session) { module.added.Add(1) })
			p.OnUpdated(func() { module.updated.Add(1) })
			p.OnEstablishmentUnresponsive(func() { module.unresponsive.Add(1) })
			p.OnUpdated(func() { panic("observer") })
			p.OnSessionAdded(func(*exchange.Session) { host.added.Add(1) })
			p.OnUpdated(func() { host.updated.Add(1) })
			p.OnEstablishmentUnresponsive(func() { host.unresponsive.Add(1) })
		})
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		connectAsync(p, ConnectOptions{ConnectionTimeout: -1})
		h.sigma1(t, addr1)
		for range 40 {
			h.clock.Advance(10 * time.Second)
			if host.unresponsive.Load() > 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		eventually(t, "the unresponsive establishment", func() bool { return host.unresponsive.Load() == 1 })
		synctest.Wait()
		if m, o := module.unresponsive.Load(), host.unresponsive.Load(); m != 1 || o != 1 {
			t.Fatalf("establishment unresponsive: module %d, host %d, want 1 each", m, o)
		}
		h.set.Adopt(h.secureSession(t, 0x12, udpAddr("[fd00::7]:5540"))) // a new address: the descriptor is saved
		eventually(t, "the saved descriptor", func() bool { return host.updated.Load() > 0 })
		synctest.Wait()
		if m, o := module.added.Load(), host.added.Load(); m != 1 || o != 1 {
			t.Fatalf("session added: module %d, host %d, want 1 each", m, o)
		}
		if m, o := module.updated.Load(), host.updated.Load(); m == 0 || m != o {
			t.Fatalf("updated: module %d, host %d, want the same count", m, o)
		}
	})
}

// TestPeerAddedObserversSeeAnAdoptedSession: a session an Adopt of the
// same address hands a peer from another goroutine while the call that
// created the peer still runs the set's peer-added observers is taken at
// once — the Adopt does not wait — and announced once they returned, so
// the session observer they register sees it exactly once
// (PeerSet.ts:121-124 and :131-133 at effbe2151 order the two by
// construction). Before, the session was announced to no observer, and
// the controller's reboot armer and diagnostic trace missed it.
func TestPeerAddedObserversSeeAnAdoptedSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		entered, release := make(chan struct{}), make(chan struct{})
		var seen atomic.Int32
		h.set.OnPeerAdded(func(p *Peer) {
			close(entered)
			<-release
			p.OnSessionAdded(func(*exchange.Session) { seen.Add(1) })
		})
		go func() { _, _ = h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)}) }()
		<-entered
		s := h.secureSession(t, 0x21, udpAddr(addr1))
		p := h.set.Adopt(s) // returns while the observer still runs
		if p == nil || !slices.Contains(p.Sessions(), s) {
			t.Fatalf("Adopt = %v, want the peer holding the session at once", p)
		}
		synctest.Wait()
		if n := seen.Load(); n != 0 {
			t.Fatalf("a session was announced before the peer-added observers returned (%d)", n)
		}
		close(release)
		synctest.Wait()
		if n := seen.Load(); n != 1 {
			t.Fatalf("the session observer saw %d sessions, want the adopted one once", n)
		}
	})
}

// TestPeerAddedObserverAdoptsItsPeersSession: a peer-added observer that
// adopts a session of the same address returns — matter.js's added
// observer may add a session reentrantly, as BasicSet.add emits added
// before the adopting call adds its own (`#added`, Set.ts:140, PeerSet.ts:121-124
// at effbe2151) — and the session observer it registers after the Adopt
// sees exactly one session-added for it.
func TestPeerAddedObserverAdoptsItsPeersSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		s := h.secureSession(t, 0x22, udpAddr(addr1))
		var seen atomic.Int32
		returned := false
		h.set.OnPeerAdded(func(p *Peer) {
			if h.set.Adopt(s) != p {
				t.Error("the observer's Adopt did not hand the session to its peer")
			}
			p.OnSessionAdded(func(got *exchange.Session) {
				if got == s {
					seen.Add(1)
				}
			})
			returned = true
		})
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr(addr1)})
		if err != nil || !returned {
			t.Fatalf("AddKnownPeer = %v, observer returned %v", err, returned)
		}
		synctest.Wait()
		if n := seen.Load(); n != 1 || !slices.Contains(p.Sessions(), s) {
			t.Fatalf("session-added for the adopted session %d, want 1; held %v", n, slices.Contains(p.Sessions(), s))
		}
	})
}
