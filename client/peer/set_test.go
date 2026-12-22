// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/route"
)

func dur(d time.Duration) *time.Duration { return &d }
func str(s string) *string               { return &s }

// notifyActivity is client/exchange's hook (internal/exchangeseam, form
// V), asserted once at the test package's initialisation.
//
//nolint:errcheck,forcetypeassert // a hook of the wrong type is a build defect: it panics at initialisation, by design
var notifyActivity = exchangeseam.NotifyActivity.(func(*exchange.Session, bool))

func TestNewSetNeedsItsCollaborators(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		if _, err := NewSet(Context{}); err == nil {
			t.Fatal("NewSet accepted an empty context")
		}
		h := newHarness(t, func(c *Context) { c.Timing = &Timing{DelayBeforeNextAddress: time.Second} })
		if got := h.set.Timing(); got.DelayBeforeNextAddress != time.Second || got.DelayAfterPeerError != 5*time.Minute {
			t.Fatalf("Timing = %+v", got)
		}
		h.set.SetTiming(Timing{DelayAfterPeerError: time.Minute})
		if got := h.set.Timing(); got.DelayBeforeNextAddress != 45*time.Second || got.DelayAfterPeerError != time.Minute {
			t.Fatalf("SetTiming over the defaults = %+v", got)
		}
		h.set.SetHandleError(func(error) (time.Duration, bool, error) { return 0, false, nil })
		if h.set.errorHandler() == nil {
			t.Fatal("SetHandleError lost the handler")
		}
	})
}

// TestSetForGetAndUnknownFabric: For creates once and returns the same
// peer after; an unknown fabric index is refused (PeerSet.ts:159-175).
func TestSetForGetAndUnknownFabric(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.For(testAddr)
		if err != nil {
			t.Fatal(err)
		}
		if again, _ := h.set.For(testAddr); again != p || h.set.Get(testAddr) != p || !h.set.Has(testAddr) || h.set.Size() != 1 || h.set.Peers()[0] != p {
			t.Fatal("For did not return the known peer")
		}
		if p.Address() != testAddr || p.Service() == nil {
			t.Fatal("accessors")
		}
		if _, err := h.set.For(exchange.PeerAddress{FabricIndex: 9, NodeID: 1}); err == nil {
			t.Fatal("For accepted an unknown fabric")
		}
		if h.set.Get(exchange.PeerAddress{FabricIndex: 1, NodeID: 2}) != nil {
			t.Fatal("Get found an unknown peer")
		}
	})
}

// TestAddKnownPeerMergeAndCoalescedSave: the merge table of
// PeerSet.ts:315-337 — operational address and CATs replace, discovery
// data fills what the peer lacks, reported parameters only when unknown
// — and one save per burst of changes (packages/protocol/src/peer/Peer.ts:99-106 at effbe2151).
func TestAddKnownPeerMergeAndCoalescedSave(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var updates atomic.Int32
		h := newHarness(t, nil)
		onEveryUpdate(h.set, func() { updates.Add(1) })
		first := Descriptor{
			Address:                   testAddr,
			OperationalAddress:        udpAddr("[fd00::1]:5540"),
			DiscoveryData:             &discovery.TXTData{SII: dur(800 * time.Millisecond), DN: str("old")},
			ReportedSessionParameters: &sessionparams.Parameters{SessionIdleInterval: 900},
		}
		p, err := h.set.AddKnownPeer(first)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Service().Reachable() {
			t.Fatal("a known operational address does not make the service reachable (Peer.ts:119-122)")
		}
		before := h.store.Saves()
		if _, err := h.set.AddKnownPeer(Descriptor{
			Address:                   testAddr,
			OperationalAddress:        udpAddr("[fd00::2]:5540"),
			DiscoveryData:             &discovery.TXTData{SII: dur(time.Second), SAI: dur(400 * time.Millisecond)},
			ReportedSessionParameters: &sessionparams.Parameters{SessionIdleInterval: 100},
		}); err != nil {
			t.Fatal(err)
		}
		d := p.Descriptor()
		if d.OperationalAddress.String() != "[fd00::2]:5540" ||
			*d.DiscoveryData.SII != 800*time.Millisecond || *d.DiscoveryData.SAI != 400*time.Millisecond || *d.DiscoveryData.DN != "old" ||
			d.ReportedSessionParameters.SessionIdleInterval != 900 {
			t.Fatalf("merged descriptor %+v / %+v", d, *d.DiscoveryData)
		}
		eventually(t, "the coalesced save", func() bool { return h.store.Saves() == before+1 && updates.Load() >= 1 })
		synctest.Wait()
		if n := h.store.Saves(); n != before+1 {
			t.Fatalf("%d saves for one burst, want 1", n-before)
		}
		// A descriptor that changes nothing saves nothing.
		if _, err := h.set.AddKnownPeer(Descriptor{Address: testAddr, OperationalAddress: udpAddr("[fd00::2]:5540")}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if n := h.store.Saves(); n != before+1 {
			t.Fatal("an unchanged descriptor was saved")
		}
		stored, _ := h.store.LoadPeers(context.Background(), 1)
		if len(stored) != 1 || stored[0].OperationalAddress.String() != "[fd00::2]:5540" {
			t.Fatalf("stored %+v", stored)
		}
	})
}

// TestServiceChangeUpdatesDiscoveryData: the TXT record's keys overlay the
// discovery data, and a record without SII clears the one an earlier
// record stated (Peer.ts:126-135).
func TestServiceChangeUpdatesDiscoveryData(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{Address: testAddr, DiscoveryData: &discovery.TXTData{DN: str("kept"), SAT: dur(time.Second)}})
		h.mdns.announce(t, srvRR(h.qname, h.hostQ, 5540, 120), txtRR(h.qname, 120, "SII=800", "SAI=300"), aaaaRR(h.hostQ, "fd00::7", 120))
		eventually(t, "the TXT record", func() bool {
			dd := p.Descriptor().DiscoveryData
			return dd != nil && dd.SII != nil && *dd.SII == 800*time.Millisecond
		})
		dd := p.Descriptor().DiscoveryData
		if dd.SAT != nil || *dd.DN != "kept" || *dd.SAI != 300*time.Millisecond {
			t.Fatalf("discovery data %+v", dd)
		}
		sp := p.SessionParameters()
		if sp.SessionIdleInterval != 800 || sp.SessionActiveInterval != 300 || sp.SessionActiveThreshold != exchange.FallbackActiveThreshold {
			t.Fatalf("SessionParameters from TXT = %+v", sp)
		}
		// The replacement arrives later on the bubble's clock, as matter.js's
		// test advances MockTime before it (DnssdNamesTest.ts:1203-1215 at
		// effbe2151): the old record's eviction changes the parameters only
		// when a TXT record installed strictly after it remains
		// (IpService.ts:240-247, Service.isSuperseded). Without the advance
		// the step raced the first wait — when that wait found the record
		// without sleeping, both records carried one InstalledAt, the
		// eviction was no supersession and the peer kept SII.
		time.Sleep(time.Second)
		h.mdns.announce(t, txtRR(h.qname, 0, "SII=800", "SAI=300"), txtRR(h.qname, 120, "SAI=500"))
		eventually(t, "the second TXT record", func() bool {
			dd := p.Descriptor().DiscoveryData
			return dd.SII == nil && dd.SAI != nil && *dd.SAI == 500*time.Millisecond
		})
	})
}

// TestAdoptSessions: a CASE session of our fabric becomes its peer's —
// operational address and reported parameters follow it, NewestSession is
// the one last heard from, and a closing session leaves the peer, the last
// firing Disconnected (PeerSet.ts:95-125, Peer.ts:141-187, :562-592).
func TestAdoptSessions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var disconnected atomic.Int32
		h := newHarness(t, nil)
		h.set.OnDisconnected(func(*Peer) { disconnected.Add(1) })
		if h.set.Adopt(nil) != nil {
			t.Fatal("adopted nil")
		}
		unsec, _ := h.mgr.NewUnsecuredSession(route.FromUDPAddr(udpAddr("[fd00::9]:5540")), nil)
		if h.set.Adopt(unsec) != nil {
			t.Fatal("adopted an unsecured session")
		}
		s1 := h.secureSession(t, 0x10, udpAddr("[fd00::1]:5540"))
		p := h.set.Adopt(s1)
		if p == nil || h.set.Get(testAddr) != p || p.Descriptor().OperationalAddress.String() != "[fd00::1]:5540" {
			t.Fatal("Adopt did not create the peer at the session's address")
		}
		h.clock.Advance(time.Second)
		s2 := h.secureSession(t, 0x11, udpAddr("[fd00::2]:5540"))
		h.set.Adopt(s2)
		if h.set.Adopt(s2) != p || len(p.Sessions()) != 2 {
			t.Fatalf("second session: %d sessions", len(p.Sessions()))
		}
		if p.NewestSession() != s2 || !p.HasSession() || p.Descriptor().OperationalAddress.String() != "[fd00::2]:5540" {
			t.Fatal("NewestSession is not the session last heard from")
		}
		s2.HandlePeerLoss(errors.New("gone"))
		if p.NewestSession() != s1 {
			t.Fatal("a lost session is still the newest")
		}
		eventually(t, "the lost session to leave", func() bool { return len(p.Sessions()) == 1 })
		if disconnected.Load() != 0 {
			t.Fatal("Disconnected with a session left")
		}
		s1.Close()
		eventually(t, "Disconnected", func() bool { return disconnected.Load() == 1 && !p.HasSession() })
	})
}

// TestSessionParametersPreferTheReport: reported values win over the TXT
// record, which fills only what the report leaves out (Peer.ts:296-309).
func TestSessionParametersPreferTheReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.AddKnownPeer(Descriptor{
			Address:                   testAddr,
			DiscoveryData:             &discovery.TXTData{SII: dur(800 * time.Millisecond), SAI: dur(400 * time.Millisecond), SAT: dur(2 * time.Second)},
			ReportedSessionParameters: &sessionparams.Parameters{SessionIdleInterval: 1000, DataModelRevision: 19},
		})
		got := p.SessionParameters()
		if got.SessionIdleInterval != 1000 || got.SessionActiveInterval != 400 || got.SessionActiveThreshold != 2000 || got.DataModelRevision != 19 {
			t.Fatalf("SessionParameters = %+v", got)
		}
	})
}

// TestCloseDeleteAndDisconnect: Close sends CloseSession for each session
// and leaves the set (Peer.ts:534-556); Delete forgets the resumption
// record and the stored descriptor (:520-532); Disconnect with a cause
// gives the sessions up without a word (:495-518).
func TestCloseDeleteAndDisconnect(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		s := h.secureSession(t, 0x20, udpAddr("[fd00::1]:5540"))
		p := h.set.Adopt(s)
		_ = h.resume.SaveResumptionRecord(context.Background(), handshake.ResumptionRecord{Peer: testAddr})
		_ = h.store.SavePeer(context.Background(), p.Descriptor())
		h.udp.drain()
		p.Delete(context.Background())
		if d := h.udp.next(t); d.to.String() != "[fd00::1]:5540" {
			t.Fatalf("CloseSession went to %v", d.to)
		}
		if !s.IsClosed() || h.set.Has(testAddr) {
			t.Fatal("Close left the session or the peer")
		}
		if _, ok, _ := h.resume.FindResumptionRecord(context.Background(), testAddr); ok {
			t.Fatal("Delete kept the resumption record")
		}
		if got, _ := h.store.LoadPeers(context.Background(), 1); len(got) != 0 {
			t.Fatal("Delete kept the stored descriptor")
		}
		p.Close(context.Background()) // idempotent

		q, _ := h.set.For(testAddr)
		s2 := h.secureSession(t, 0x21, udpAddr("[fd00::1]:5540"))
		h.set.Adopt(s2)
		q.Disconnect(context.Background(), nil)
		if s2.IsPeerLost() {
			t.Fatal("Disconnect without a cause touched the session")
		}
		h.udp.drain()
		h.set.Disconnect(context.Background())
		q.Disconnect(context.Background(), errors.New("removed"))
		if !s2.IsPeerLost() || !s2.IsClosed() {
			t.Fatal("Disconnect with a cause kept the session")
		}
		h.udp.none(t)
		if !h.set.isDisconnected() {
			t.Fatal("Set.Disconnect")
		}
	})
}

// TestInitiateConnectionWithLiveSession (W4-ctlnet-04): a connection
// requested while the peer already holds a live session — one a process
// adopted after the caller looked — completes at once and starts no
// second process (no second CASE handshake). Mirrors matter.js
// Peer.ts:429-453, which checks newestSession() and starts the process in
// one turn of the event loop.
func TestInitiateConnectionWithLiveSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p := h.set.Adopt(h.secureSession(t, 0x12, udpAddr("[fd00::1]:5540")))
		c := p.initiateConnection(ConnectOptions{})
		if c == nil || c.fatal != nil || !isDone(c.done) {
			t.Fatalf("connection %+v: want a completed one without error", c)
		}
		p.mu.Lock()
		running := p.connecting
		p.mu.Unlock()
		if running != nil {
			t.Fatal("a connection process started next to a live session")
		}
	})
}

func isDone(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// TestCloseSweepsSessionsAfterWorkers (W4-ctlnet-05): a CASE session an
// attempt registers while Close runs — after Close's first sweep, before
// the workers are done — is closed too, not left owned by nobody. Mirrors
// the close order of matter.js Peer.close (Peer.ts:537-556).
func TestCloseSweepsSessionsAfterWorkers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, _ := h.set.For(testAddr)
		late := make(chan *exchange.Session, 1)
		p.workers.Add(1)
		go func() {
			defer p.workers.Done()
			<-p.ctx.Done() // the attempt's handshake returns as Close cancels
			s := h.secureSession(t, 0x22, udpAddr("[fd00::1]:5540"))
			h.set.Adopt(s) // the closing peer declines it
			late <- s
		}()
		p.Close(context.Background())
		if s := <-late; !s.IsClosed() {
			t.Fatal("a session established during Close stayed open")
		}
	})
}

// TestNewestSessionActivityParityMatterJS ports two SessionManagerTest.ts
// cases of matter.js's maybeSessionFor (effbe2151), whose Go twin is
// Peer.NewestSession: "returns session with most recent activeTimestamp,
// not timestamp" (:267-305 — a session's own sends move its timestamp,
// only a message from the peer moves the active stamp the order sorts by)
// and "prefers the session heard from last when the clock stepped back
// between them" (:1292-1302 — the order is monotonic, so a backward
// wall-clock step between two sessions' traffic does not reverse it).
func TestNewestSessionActivityParityMatterJS(t *testing.T) {
	t.Parallel()
	t.Run("returns the session with the most recent active stamp, not the last sent on", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, nil)
			s1 := h.secureSession(t, 0x0100, udpAddr("[fd00::1]:5540"))
			p := h.set.Adopt(s1)
			h.clock.Advance(time.Second)
			s2 := h.secureSession(t, 0x0200, udpAddr("[fd00::1]:5540"))
			h.set.Adopt(s2)
			h.clock.Advance(time.Second)
			notifyActivity(s1, false) // sent on s1: its timestamp moves, its active stamp does not
			if got := p.NewestSession(); got != s2 {
				t.Fatalf("NewestSession = %#x, want s2 (the peer was heard from on it last)", got.ID())
			}
		})
	})
	t.Run("prefers the session heard from last when the clock stepped back between them", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, nil)
			s1 := h.secureSession(t, 0x0100, udpAddr("[fd00::1]:5540"))
			p := h.set.Adopt(s1)
			s2 := h.secureSession(t, 0x0200, udpAddr("[fd00::1]:5540"))
			h.set.Adopt(s2)
			h.clock.Advance(time.Second)
			notifyActivity(s1, true)
			h.clock.StepWall(-time.Hour)
			h.clock.Advance(time.Second)
			notifyActivity(s2, true)
			if got := p.NewestSession(); got != s2 {
				t.Fatalf("NewestSession = %#x, want s2 (heard from last, on the wall clock an hour earlier)", got.ID())
			}
		})
	})
}
