// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// The manager's queue cases of matter.js's OtaTest
// (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151) that report an
// attempt's status to the manager themselves (reportStatus,
// OtaTest.ts:123-134) rather than have a device download the image. Here the
// startUp and the resubscription, for which matter.js restarts or resubscribes
// the device, are calls of the manager too. The cases that run a device are
// the controller's (controller/ota_parity_matterjs_test.go).

var testPeer = exchange.PeerAddress{FabricIndex: 1, NodeID: 0x11}

type managerRig struct {
	m     *Manager
	clock *clocktest.Fake

	mu     sync.Mutex
	failed []exchange.PeerAddress
	done   []exchange.PeerAddress
	// on, when set, is told each event the manager emits (onEvent).
	on func(softwareupdate.UpdateEvent)
	// gone and basic are testPeer's node (nodeOf).
	gone  bool
	basic basicinfo.State
	// extra are further present peers with testPeer's node.
	extra map[exchange.PeerAddress]bool
	// notApplicable has the nodes present but not applicable for updates.
	notApplicable bool
}

func newManagerRig(t *testing.T, edit func(*Config)) *managerRig {
	t.Helper()
	r := &managerRig{clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))}
	cfg := Config{
		Registry: &client.Registry{}, Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}), Clock: r.clock,
		Logger: slog.New(slog.DiscardHandler),
	}
	if edit != nil {
		edit(&cfg)
	}
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The outcomes and every event, as the change emits them.
	m.tap(r.record)
	// The manager online without its timers (#nodeOnline's suppressUpdates
	// lifted); no announcements to send.
	m.mu.Lock()
	m.suppress = false
	m.mu.Unlock()
	// testPeer's node: present, applicable on endpoint 0, at version 0 as
	// OtaTest's device (initSiteWithoutTestImages).
	r.basic = basicinfo.State{VendorId: 0xFFF1, ProductId: 0x8001}
	m.seams().node = r.nodeOf
	t.Cleanup(m.Close)
	r.m = m
	return r
}

// nodeOf is the rig's node seam: testPeer's node unless gone.
func (r *managerRig) nodeOf(p exchange.PeerAddress) (nodeView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if (p != testPeer || r.gone) && !r.extra[p] {
		return nodeView{}, false
	}
	basic, endpoint := r.basic, datatype.EndpointNumber(0)
	if r.notApplicable {
		return nodeView{basic: &basic}, true
	}
	return nodeView{basic: &basic, endpoint: &endpoint}, true
}

// setNode changes testPeer's node: gone, and its cached Basic Information.
func (r *managerRig) setNode(gone bool, edit func(*basicinfo.State)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gone = gone
	if edit != nil {
		edit(&r.basic)
	}
}

// queue adds the consent and the queued entry #storeConsent leaves for
// an applicable node (SoftwareUpdateManager.ts:1590-1625 at effbe2151),
// without the queue run; with status, the entry is in progress following
// an answered attempt that offers target and reports status at the current
// time, as after reportStatus (OtaTest.ts:123-134).
func (r *managerRig) queue(target uint32, status *mattercore.OTAUpdateStatus) *queueEntry {
	t := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: target}
	e := &queueEntry{Target: t, peer: testPeer, phase: &updatePhase{state: phaseQueued}}
	r.m.mu.Lock()
	if status != nil {
		a := r.m.attempts.Begin(testOTAPeer)
		if !r.m.attempts.OfferUpdate(a, binary.BigEndian.AppendUint64(nil, lastUpdateToken.Add(1)), target) {
			panic("no offer")
		}
		r.m.attempts.AnswerAttempt(a)
		r.m.attempts.ReportStatus(a, *status)
		e.phase = &updatePhase{state: phaseProgress, attempt: a}
	}
	r.m.consents[testPeer] = &consent{Target: t, peer: testPeer}
	r.m.queue = append(r.m.queue, e)
	r.m.mu.Unlock()
	return e
}

func (r *managerRig) counts() (failed, done int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.failed), len(r.done)
}

func statusPtr(s mattercore.OTAUpdateStatus) *mattercore.OTAUpdateStatus { return &s }

// TestManagerCancelledResetsForRetryParity: a Cancelled status (a BDX
// interruption) resets the entry for a retry and reports no failure —
// OtaTest.ts:1566-1619, #reportAttemptStatus
// (SoftwareUpdateManager.ts:2037-2066 at effbe2151).
func TestManagerCancelledResetsForRetryParity(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	e := r.queue(2, statusPtr(mattercore.OTAUpdateDownloading))
	providerPorts{r.m}.ReportAttemptStatus(context.Background(), e.phase.attempt, mattercore.OTAUpdateCancelled)
	q := r.m.QueuedUpdates()
	if len(q) != 1 || q[0].Status != softwareupdate.PendingQueued || q[0].LastProgressStatus == nil || *q[0].LastProgressStatus != mattercore.OTAUpdateUnknown {
		t.Fatalf("queue %+v, want one queued entry with status Unknown", q)
	}
	if failed, _ := r.counts(); failed != 0 {
		t.Errorf("%d updateFailed, want 0", failed)
	}
}

// TestManagerStalledAfterApplyDelayParity: an Applying update counts as in
// progress while the device waits out its apply delay and is given up only
// after that delay plus the progress timeout — OtaTest.ts:2039-2074,
// queuedUpdates (SoftwareUpdateManager.ts:392-430).
func TestManagerStalledAfterApplyDelayParity(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	r.queue(2, nil)
	a := deliverOffer(t, r, 2)
	if !(providerPorts{r.m}).ApplyUpdate(context.Background(), testOTAPeer, a.Token(), 2, 30*time.Minute) {
		t.Fatal("the apply was refused")
	}
	statusOf := func() softwareupdate.PendingStatus {
		q := r.m.QueuedUpdates()
		if len(q) == 0 {
			return ""
		}
		return q[0].Status
	}
	r.clock.Advance(40 * time.Minute)
	if s := statusOf(); s != softwareupdate.PendingInProgress {
		t.Fatalf("after 40 min %q, want in-progress", s)
	}
	r.clock.Advance(10 * time.Minute)
	if s := statusOf(); s != softwareupdate.PendingStalled && s != softwareupdate.PendingQueued {
		t.Fatalf("after 50 min %q, want stalled or queued", s)
	}
}

// TestManagerApplyFailureOnStartUpParity: a startUp with the previous
// version after Applying fails the update, which the queue then no longer
// lists — OtaTest.ts:2158-2236, #onSoftwareVersionChanged
// (SoftwareUpdateManager.ts:1035-1089).
func TestManagerApplyFailureOnStartUpParity(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	r.queue(2, statusPtr(mattercore.OTAUpdateApplying))
	r.m.onSoftwareVersionChanged(testPeer, 1, true)
	if failed, _ := r.counts(); failed != 1 {
		t.Fatalf("%d updateFailed, want 1", failed)
	}
	if q := r.m.QueuedUpdates(); len(q) != 0 {
		t.Errorf("queue %+v, want empty", q)
	}
}

// TestManagerSuppressNextStartUpParity: the startUp on the session the
// provider took the restart's QueryImage on is suppressed; one on another
// session is not; the suppression is consumed either way —
// OtaTest.ts:3286-3373 and :3375-3456, #suppressNextStartUp
// (SoftwareUpdateManager.ts:1729-1731) and #onSoftwareVersionChanged
// (:1035-1089), at effbe2151. The suppression is recorded as the
// admission of a restart query records it (provider.go AdmitQuery); that
// half is TestManagerRestartQuerySuppressesOnlyAQueuedUpdateParity. The
// first row's update still waits for its apply, where a startUp fails
// nothing either way: the row shows the suppression consumed, not that it
// kept a failure away.
func TestManagerSuppressNextStartUpParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		status            mattercore.OTAUpdateStatus
		session, suppress uint16
		wantFailed        int
	}{
		{"matching session suppresses", mattercore.OTAUpdateWaitForApply, 42, 42, 0},
		{"different session does not suppress", mattercore.OTAUpdateApplying, 77, 999, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, func(c *Config) {
				c.SessionID = func(p exchange.PeerAddress) (datatype.SessionID, bool) {
					return datatype.SessionID(tc.session), p == testPeer
				}
			})
			r.queue(2, statusPtr(tc.status))
			r.m.mu.Lock()
			r.m.startUpSuppress[testPeer] = datatype.SessionID(tc.suppress)
			r.m.mu.Unlock()
			r.m.onSoftwareVersionChanged(testPeer, 1, true)
			if failed, _ := r.counts(); failed != tc.wantFailed {
				t.Errorf("%d updateFailed, want %d", failed, tc.wantFailed)
			}
			r.m.mu.Lock()
			_, pending := r.m.startUpSuppress[testPeer]
			r.m.mu.Unlock()
			if pending {
				t.Error("the suppression was not consumed")
			}
		})
	}
}

// TestManagerAppliedUpdateAfterResubscriptionParity: an Applying update
// whose node reports, over a subscription established after its restart
// deadline, a version below the target failed; one at or above it, one
// resubscribed before the deadline or during its apply delay, and one
// waiting for its apply are kept — OtaTest.ts:2242-2387 (the outcome
// half), #onSubscribedAfterApply (SoftwareUpdateManager.ts:1098-1118). The
// armer's half of these cases (that the resubscription is forced past the
// deadline) is RebootResubscribeArmerTest's (client/peer).
func TestManagerAppliedUpdateAfterResubscriptionParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		status     mattercore.OTAUpdateStatus
		target     uint32
		applyDelay time.Duration
		after      time.Duration
		wantFailed int
	}{
		{"fails with the previous version (apply delay none)", mattercore.OTAUpdateApplying, 2, 0, 4 * time.Minute, 1},
		{"fails with the previous version (apply delay 2 min)", mattercore.OTAUpdateApplying, 2, 2 * time.Minute, 6 * time.Minute, 1},
		{"keeps at or above the target version", mattercore.OTAUpdateApplying, 1, 0, 4 * time.Minute, 0},
		{"keeps before its restart deadline", mattercore.OTAUpdateApplying, 2, 0, 0, 0},
		{"keeps during its apply delay", mattercore.OTAUpdateApplying, 2, 30 * time.Minute, 4 * time.Minute, 0},
		{"keeps an update that waits for its apply", mattercore.OTAUpdateWaitForApply, 2, 0, 6 * time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, nil)
			r.queue(tc.target, nil)
			a := deliverOffer(t, r, tc.target)
			if tc.status == mattercore.OTAUpdateApplying {
				if !(providerPorts{r.m}).ApplyUpdate(context.Background(), testOTAPeer, a.Token(), tc.target, tc.applyDelay) {
					t.Fatal("the apply was refused")
				}
			} else {
				providerPorts{r.m}.ReportAttemptStatus(context.Background(), a, tc.status)
			}
			r.clock.Advance(tc.after)
			r.m.subscribedAfterApply(testPeer, 1)
			failed, _ := r.counts()
			if failed != tc.wantFailed {
				t.Errorf("%d updateFailed, want %d", failed, tc.wantFailed)
			}
			if q := r.m.QueuedUpdates(); len(q) != 1-tc.wantFailed {
				t.Errorf("queue %+v, want %d entries", q, 1-tc.wantFailed)
			}
		})
	}
}

// TestManagerCleanupPurgesTestImagesParity: with test images not allowed
// the update check purges the stored test-mode image and keeps the prod
// and local ones — OtaTest.ts:3457-3501, #cleanupObsoleteUpdates
// (SoftwareUpdateManager.ts:734-799).
func TestManagerCleanupPurgesTestImagesParity(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	image, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 2, SoftwareVersionString: "v2.0.0",
		Payload: bytes.Repeat([]byte{0x5A}, 1024),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, mode := range []softwareupdate.Mode{softwareupdate.ModeTest, softwareupdate.ModeProd, softwareupdate.ModeLocal} {
		if _, err := r.m.cfg.Images.Store(ctx, image, mode, nil); err != nil {
			t.Fatal(err)
		}
	}
	modes := func() map[softwareupdate.Mode]int {
		out := map[softwareupdate.Mode]int{}
		for _, st := range r.m.cfg.Images.Find(ctx, softwareupdate.FindOptions{}) {
			out[st.Mode]++
		}
		return out
	}
	if got := modes(); got[softwareupdate.ModeTest] != 1 || got[softwareupdate.ModeProd] != 1 || got[softwareupdate.ModeLocal] != 1 {
		t.Fatalf("stored %v, want one of each mode", got)
	}
	if err := r.m.CheckForUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := modes(); got[softwareupdate.ModeTest] != 0 || got[softwareupdate.ModeProd] != 1 || got[softwareupdate.ModeLocal] != 1 {
		t.Errorf("after the check %v, want the test image purged", got)
	}
}

// record counts the updateFailed and updateDone the manager emits and
// hands every event to the test's on.
func (r *managerRig) record(ev softwareupdate.UpdateEvent) {
	r.mu.Lock()
	switch ev.Kind { //nolint:exhaustive // the rig counts the two outcomes; on sees every kind
	case softwareupdate.UpdateFailed:
		r.failed = append(r.failed, ev.Peer)
	case softwareupdate.UpdateDone:
		r.done = append(r.done, ev.Peer)
	}
	on := r.on
	r.mu.Unlock()
	if on != nil {
		on(ev)
	}
}

// onEvent has fn told each event the manager emits, on the emitting
// goroutine, as the change ends.
func (r *managerRig) onEvent(fn func(softwareupdate.UpdateEvent)) {
	r.mu.Lock()
	r.on = fn
	r.mu.Unlock()
}
