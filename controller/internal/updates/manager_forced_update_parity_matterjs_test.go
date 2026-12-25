// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/peer"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// Consents given and removed, forced updates and the turn of the next node:
// OtaTest (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151) over
// forceUpdate, addUpdateConsent and removeConsent
// (SoftwareUpdateManager.ts:1482-1723 at effbe2151).

// secondPeer is a second node with an OTA requestor, of testPeer's product.
var secondPeer = exchange.PeerAddress{FabricIndex: testPeer.FabricIndex, NodeID: 0x22}

// addSecondPeer commissions secondPeer.
func (r *managerRig) addSecondPeer() {
	r.mu.Lock()
	r.extra = map[exchange.PeerAddress]bool{secondPeer: true}
	r.mu.Unlock()
}

func (r *managerRig) secondConsentsTo(t *testing.T, version uint32) {
	t.Helper()
	if _, err := r.m.AddUpdateConsent(context.Background(), secondPeer, testTarget(version)); err != nil {
		t.Fatal(err)
	}
}

// countCancels returns a counter of the disablePeer calls from now on.
func (r *managerRig) countCancels() *int {
	n := new(int)
	r.m.seams().disableTransfer = func(exchange.PeerAddress) error { *n++; return nil }
	return n
}

func wantAnnouncedTo(t *testing.T, l *announceLog, want ...exchange.PeerAddress) {
	t.Helper()
	if got := l.announcedTo(); !slices.Equal(got, want) {
		t.Fatalf("announced to %v, want %v", got, want)
	}
}

// TestManagerOneConsentPerNodeParity: a node has one consent, and its queued
// update takes that version.
func TestManagerOneConsentPerNodeParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:4512
	t.Run("replaces the consent for a lower version when one for a higher version is added, and updates to the higher", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.consentTo(t, 2)
		wantConsentsAndTargets(t, r, []uint32{2}, []uint32{2})
	})
	// OtaTest.ts:4522
	t.Run("moves a queued update to the version of a new consent also while the node cannot be updated", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.interceptAnnouncements(hanging)
		r.consentTo(t, 1)
		r.setApplicable(false)
		if r.consentTo(t, 2) {
			t.Fatal("the update of a node that cannot be updated reported queued")
		}
		wantConsentsAndTargets(t, r, []uint32{2}, []uint32{2})
	})
	// OtaTest.ts:4548
	t.Run("removes the consent and the queued update of a node when no version is named", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.interceptAnnouncements(hanging)
		r.consentTo(t, 1)
		r.consentTo(t, 2)
		r.removeConsent(t, 0)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:4738
	t.Run("cancels a BDX transfer without a queued update only when all consents of the node are removed", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		cancels := r.countCancels()
		r.removeConsent(t, 7)
		if *cancels != 0 {
			t.Fatalf("%d cancels after the consent for one version was removed, want none", *cancels)
		}
		r.removeConsent(t, 0)
		if *cancels != 1 {
			t.Fatalf("%d cancels after all consents were removed, want 1", *cancels)
		}
	})
	// OtaTest.ts:4785
	t.Run("stores no consent for a version the node already runs", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.interceptAnnouncements(hanging)
		if r.consentTo(t, 0) {
			t.Fatal("an update to the running version reported queued")
		}
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:4695
	t.Run("queues a consent below the newest version at the update check and asks for consent to the newest", func(t *testing.T) {
		t.Parallel()
		r, query := selectionRig(t, false, false)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		r.storeImage(t, 2, softwareupdate.ModeProd)
		r.setApplicable(false)
		r.consentTo(t, 1)
		r.setApplicable(true)
		r.interceptAnnouncements(hanging)
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{})
		if got := query(); len(got) != 1 || got[0].version != 2 {
			t.Fatalf("the check asked for %+v, want version 2 only", got)
		}
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
	})
	// OtaTest.ts:6140
	t.Run("reports no update available for the version of a failed consent, but for a newer one", func(t *testing.T) {
		t.Parallel()
		r, _ := failedRig(t, 1, nil)
		var asked []uint32
		r.onEvent(func(ev softwareupdate.UpdateEvent) {
			if ev.Kind == softwareupdate.UpdateAvailable {
				asked = append(asked, ev.Info.SoftwareVersion)
			}
		})
		check := func() {
			t.Helper()
			if _, err := r.m.checkProductForUpdates(context.Background(), 0xFFF1, 0x8001, 0,
				[]prepared{{peer: testPeer, vendorID: 0xFFF1, productID: 0x8001}}, true); err != nil {
				t.Fatal(err)
			}
		}
		r.storeImage(t, 1, softwareupdate.ModeProd)
		check()
		if len(asked) != 0 {
			t.Fatalf("asked for %v, want nothing for the version that failed", asked)
		}
		r.storeImage(t, 2, softwareupdate.ModeProd)
		check()
		if !slices.Equal(asked, []uint32{2}) {
			t.Fatalf("asked for %v, want version 2", asked)
		}
	})
}

// TestManagerRefusesAForcedUpdateParity: a refused forced update changes
// nothing — not the consent, the queued update, the outcomes or the right
// to apply an offer made before.
func TestManagerRefusesAForcedUpdateParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string // OtaTest's title
		runs   uint32
		target softwareupdate.Target
		want   error
		reason string
	}{
		// OtaTest.ts:4672
		{
			name:   "changes no consent and no apply right when a forced update is refused for another product",
			target: softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8002, TargetSoftwareVersion: 2}, want: softwareupdate.ErrMismatch,
		},
		// OtaTest.ts:4750
		{
			name:   "refuses a forced update to the version the node already runs, without changing anything",
			target: testTarget(0), want: softwareupdate.ErrNotApplicable, reason: "already, the target is",
		},
		// OtaTest.ts:6720
		{
			name: "refuses a forced update to a version below the one the node runs, without changing anything", runs: 2,
			target: testTarget(1), want: softwareupdate.ErrNotApplicable, reason: "already, the target is",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, nil)
			r.setNode(false, func(s *basicinfo.State) { s.SoftwareVersion = tc.runs })
			r.interceptAnnouncements(hanging)
			r.consentTo(t, 3)
			a := deliverOffer(t, r, 3)
			out := r.outcomes()
			err := r.m.ForceUpdate(context.Background(), testPeer, tc.target)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("ForceUpdate: %v, want %v (%s)", err, tc.want, tc.reason)
			}
			out.want(t)
			wantConsentsAndTargets(t, r, []uint32{3}, []uint32{3})
			if !r.applyUpdate(a.Token(), 3) {
				t.Fatal("the offer made before lost its apply right")
			}
		})
	}
	// OtaTest.ts:6110
	t.Run("refuses a consent and a forced update for another vendor than the node's, and changes nothing", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		target := softwareupdate.Target{VendorID: 0xFFF2, ProductID: 0x8001, TargetSoftwareVersion: 1}
		if _, err := r.m.AddUpdateConsent(context.Background(), testPeer, target); !errors.Is(err, softwareupdate.ErrMismatch) {
			t.Fatalf("AddUpdateConsent: %v, want ErrMismatch", err)
		}
		if err := r.m.ForceUpdate(context.Background(), testPeer, target); !errors.Is(err, softwareupdate.ErrMismatch) {
			t.Fatalf("ForceUpdate: %v, want ErrMismatch", err)
		}
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:6090
	t.Run("refuses a consent and a forced update for a peer address no node has, and creates no node", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		unknown := exchange.PeerAddress{FabricIndex: testPeer.FabricIndex, NodeID: 0xFFFE}
		if _, err := r.m.AddUpdateConsent(context.Background(), unknown, testTarget(1)); !errors.Is(err, softwareupdate.ErrNoNode) {
			t.Fatalf("AddUpdateConsent: %v, want ErrNoNode", err)
		}
		if err := r.m.ForceUpdate(context.Background(), unknown, testTarget(1)); !errors.Is(err, softwareupdate.ErrNoNode) {
			t.Fatalf("ForceUpdate: %v, want ErrNoNode", err)
		}
		if r.m.HasConsent(unknown, 0) || len(r.m.cfg.Registry.Nodes()) != 0 {
			t.Fatal("the refused calls left a consent or a node")
		}
	})
}

// TestManagerForcedDuringATransferParity: a running BDX transfer decides
// what a forced update may do (forceUpdate's table).
func TestManagerForcedDuringATransferParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:6373
	t.Run("keeps the running BDX transfer of the target when the update is forced again", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		a := deliverOffer(t, r, 1)
		cancels := r.countCancels()
		r.withTransfer(&fakeTransfer{})
		r.force(t, 1)
		r.settle(t, l)
		wantPhases(t, r, phase{1, "progress", tokenHex(a)})
		wantAnnouncements(t, l, 1)
		if *cancels != 0 {
			t.Fatalf("%d cancels, want the transfer kept", *cancels)
		}
	})
	// OtaTest.ts:6398
	t.Run("refuses a forced update while a delegated BDX transfer of another version runs, and changes no consent", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.interceptAnnouncements(answered)
		deliverOffer(t, r, 2) // the node obtained the consent itself: nothing stored or queued
		cancels := r.countCancels()
		r.withTransfer(&fakeTransfer{})
		err := r.m.ForceUpdate(context.Background(), testPeer, testTarget(1))
		if !errors.Is(err, softwareupdate.ErrNotApplicable) || !strings.Contains(err.Error(), "transfers version 2 right now") {
			t.Fatalf("ForceUpdate: %v, want refused for the transfer of version 2", err)
		}
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
		if *cancels != 0 {
			t.Fatalf("%d cancels, want the transfer kept", *cancels)
		}
	})
	// OtaTest.ts:6422
	t.Run("refuses a forced update while a BDX transfer of unknown version runs, and changes nothing", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.settle(t, l)
		r.withTransfer(&fakeTransfer{})
		err := r.m.ForceUpdate(context.Background(), testPeer, testTarget(2))
		if !errors.Is(err, softwareupdate.ErrNotApplicable) || !strings.Contains(err.Error(), "transfers an update of unknown version right now") {
			t.Fatalf("ForceUpdate: %v, want refused for the transfer of unknown version", err)
		}
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
		wantPhases(t, r, phase{1, "announced", ""})
	})
}

// TestManagerForcedUpdateAnnouncesParity: a forced update replaces the
// update underway and is announced at once, whatever other nodes wait for,
// and the queue goes on to the next node when an update leaves it.
func TestManagerForcedUpdateAnnouncesParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:4767
	t.Run("moves a stale update that a forced update to a lower version replaces to the forced version, without a failure", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 2)
		r.settle(t, l)
		out := r.outcomes()
		deliverOffer(t, r, 2)
		r.force(t, 1)
		r.settle(t, l)
		out.want(t)
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
		wantAnnouncements(t, l, 2)
	})
	// OtaTest.ts:5076
	t.Run("announces a forced update once while another node waits in the queue", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.addSecondPeer()
		l := r.interceptAnnouncementsTo(func(_ int, to exchange.PeerAddress) (bool, error) {
			if to == secondPeer {
				return false, errors.New("simulated unreachable node")
			}
			return false, nil
		})
		r.secondConsentsTo(t, 1)
		r.settle(t, l) // its announcement failed: it waits for a retry
		r.force(t, 1)
		r.settle(t, l)
		wantAnnouncedTo(t, l, secondPeer, testPeer)
		a := deliverOffer(t, r, 1)
		if !r.applyUpdate(a.Token(), 1) {
			t.Fatal("the forced update was refused its apply")
		}
		wantAnnouncedTo(t, l, secondPeer, testPeer)
	})
	// OtaTest.ts:6125
	t.Run("announces a forced update at once while the update of another node is announced", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.addSecondPeer()
		l := r.interceptAnnouncementsTo(func(_ int, to exchange.PeerAddress) (bool, error) { return to == secondPeer, nil })
		r.secondConsentsTo(t, 1)
		r.settle(t, l)
		wantAnnouncedTo(t, l, secondPeer)
		r.force(t, 1)
		r.settle(t, l)
		wantAnnouncedTo(t, l, secondPeer, testPeer)
	})
	// OtaTest.ts:6449
	t.Run("announces the next node's update when the update of a node leaves the queue as its consent is removed", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.addSecondPeer()
		l := r.interceptAnnouncements(hanging)
		r.consentTo(t, 1)
		r.settle(t, l)
		r.secondConsentsTo(t, 1)
		r.settle(t, l)
		wantAnnouncedTo(t, l, testPeer)
		r.removeConsent(t, 1)
		r.settleAborted(t, l)
		wantAnnouncedTo(t, l, testPeer, secondPeer)
	})
}

// TestManagerNodeGoneParity: what the manager holds about a node goes with
// the node, without updateDone or updateFailed, and the queue goes on
// (#forgetPeer, #dequeueIfGone; SoftwareUpdateManager.ts:312-342, :1342-1353
// at effbe2151). The consent's removal is reported as UpdateConsentChanged,
// which matter.js does not have.
func TestManagerNodeGoneParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:6181
	t.Run("drops the queued update of a node removed while updates were suppressed, without an event, when the queue runs next", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.addSecondPeer()
		l := r.interceptAnnouncements(hanging)
		r.consentTo(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		suppress := func(on bool) {
			r.m.mu.Lock()
			r.m.suppress = on
			r.m.mu.Unlock()
		}
		suppress(true)
		r.setNode(true, nil)
		r.m.NodeDeleted(testPeer)
		suppress(false)
		if got := r.phases(); len(got) != 1 {
			t.Fatalf("queue %+v before the next run, want the removed node's update still there", got)
		}
		r.secondConsentsTo(t, 1)
		r.settleAborted(t, l)
		q := r.only(t)
		if q.Peer != secondPeer {
			t.Fatalf("queued update of %v, want only the other node's", q.Peer)
		}
		out.want(t)
		wantAnnouncedTo(t, l, testPeer, secondPeer)
	})
	// OtaTest.ts:6048, the manager's half; how each way of leaving reaches
	// it is the controller's (TestOTAForgetsANodeHoweverItLeaves).
	t.Run("drops all OTA state of a node, without an event, and announces the next update", func(t *testing.T) {
		t.Parallel()
		calls := &armerCalls{}
		r, query := selectionRigWith(t, func(c *Config) { c.Armer = peer.NewRebootResubscribeArmer(calls.context(c)) })
		t.Cleanup(r.m.cfg.Armer.Close)
		r.addSecondPeer()
		r.storeImage(t, 2, softwareupdate.ModeProd)
		query() // the update found for the node
		l := r.interceptAnnouncements(hanging)
		r.consentTo(t, 2)
		r.settle(t, l)
		r.secondConsentsTo(t, 1)
		r.settle(t, l)
		pp := providerPorts{r.m}
		token := []byte{0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x01, 0x12}
		a := pp.BeginQuery(context.Background(), testOTAPeer)
		if !pp.OfferUpdate(context.Background(), a, token, 2) {
			t.Fatal("offer not made")
		}
		r.m.cfg.Armer.Arm(testPeer, 0)
		r.m.mu.Lock()
		r.m.startUpSuppress[testPeer] = 1
		r.m.observed[testPeer] = 0
		r.m.mu.Unlock()
		if len(r.m.AvailableUpdates()) != 1 {
			t.Fatal("no update found for the node before it leaves: the test shows nothing")
		}
		out := r.outcomes()
		cancels := r.countCancels()

		r.setNode(true, nil)
		r.m.NodeDeleted(testPeer)
		r.settleAborted(t, l)

		out.want(t)
		wantAnnouncedTo(t, l, testPeer, secondPeer)
		if q := r.only(t); q.Peer != secondPeer {
			t.Fatalf("queued update of %v, want only the other node's", q.Peer)
		}
		if r.m.HasConsent(testPeer, 0) || !a.Ended() || len(r.m.AvailableUpdates()) != 0 || r.m.isObserved(testPeer) || *cancels != 1 {
			t.Fatalf("consent %v, attempt ended %v, found %v, observed %v, cancels %d; want all gone and one cancel",
				r.m.HasConsent(testPeer, 0), a.Ended(), r.m.AvailableUpdates(), r.m.isObserved(testPeer), *cancels)
		}
		if held := r.m.attempts.Fabrics(); len(held) != 0 {
			t.Fatalf("attempts left on the fabrics %v", held)
		}
		r.m.mu.Lock()
		_, suppressed := r.m.startUpSuppress[testPeer]
		r.m.mu.Unlock()
		if suppressed {
			t.Fatal("the startUp suppression outlived the node")
		}
		r.clock.Advance(peer.RebootReturnTimeout(0) + time.Second)
		if lost, _ := calls.counts(); lost != 0 {
			t.Fatal("the fast resubscription of the node was not disarmed")
		}
	})
}

// settleAborted is settle where announcements left open were aborted: it
// waits for the aborted ones to return first.
func (r *managerRig) settleAborted(t *testing.T, l *announceLog) {
	t.Helper()
	eventually(t, "an aborted announcement still runs", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		for i, ctx := range l.ctxs {
			if ctx.Err() != nil && !l.returned[i] {
				return false
			}
		}
		return true
	})
	r.settle(t, l)
}

// eventually waits for cond, which another goroutine makes true.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}
