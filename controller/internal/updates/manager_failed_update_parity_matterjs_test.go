// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// How an update ends and what follows it: the failed update of OtaTest
// (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151), the consent
// given while an update runs, and the reports of an attempt that no longer
// counts. The rig's node runs version 0.

// outcomes lists the updates done and failed, in the order the manager
// emitted them, from the moment it is taken.
type outcomes struct {
	r    *managerRig
	kind []string
	peer []exchange.PeerAddress
}

func (r *managerRig) outcomes() *outcomes {
	o := &outcomes{r: r}
	r.onEvent(func(ev softwareupdate.UpdateEvent) {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch ev.Kind { //nolint:exhaustive // the outcomes only
		case softwareupdate.UpdateDone:
			o.kind, o.peer = append(o.kind, "done"), append(o.peer, ev.Peer)
		case softwareupdate.UpdateFailed:
			o.kind, o.peer = append(o.kind, "failed"), append(o.peer, ev.Peer)
		}
	})
	return o
}

func (o *outcomes) want(t *testing.T, kinds ...string) {
	t.Helper()
	o.r.mu.Lock()
	defer o.r.mu.Unlock()
	if !slices.Equal(o.kind, kinds) {
		t.Fatalf("outcomes %v, want %v", o.kind, kinds)
	}
}

// elapse lets d pass in steps of the queue check, each announcement of a
// step settled before the next.
func (r *managerRig) elapse(t *testing.T, l *announceLog, d time.Duration) {
	t.Helper()
	for ; d > 0; d -= queueCheckInterval {
		r.clock.Advance(min(d, queueCheckInterval))
		r.settle(t, l)
	}
}

// restartAt is what the node's restart into version tells the manager: the
// StartUp event, then the subscription the controller established again.
func (r *managerRig) restartAt(t *testing.T, l *announceLog, version uint32) {
	t.Helper()
	r.m.onSoftwareVersionChanged(testPeer, version, true)
	r.m.subscribedAfterApply(testPeer, version)
	r.settle(t, l)
}

func (r *managerRig) force(t *testing.T, version uint32) {
	t.Helper()
	if err := r.m.ForceUpdate(context.Background(), testPeer, testTarget(version)); err != nil {
		t.Fatal(err)
	}
}

func report(r *managerRig, a *mattercore.OTAUpdateAttempt, status mattercore.OTAUpdateStatus) {
	providerPorts{r.m}.ReportAttemptStatus(context.Background(), a, status)
}

func applied(r *managerRig, a *mattercore.OTAUpdateAttempt, version uint32) {
	providerPorts{r.m}.UpdateApplied(context.Background(), testOTAPeer, a.Token(), version)
}

func wantAnnouncements(t *testing.T, l *announceLog, n int) {
	t.Helper()
	if got := l.count(); got != n {
		t.Fatalf("%d announcements, want %d", got, n)
	}
}

// failedRig is a rig whose update to version was announced, never answered
// with a query that found an image, and so failed.
func failedRig(t *testing.T, version uint32, edit func(*Config)) (*managerRig, *announceLog) {
	t.Helper()
	r := servingRig(t, edit)
	l := r.interceptAnnouncements(answered)
	r.force(t, version)
	r.settle(t, l)
	r.m.dropUndeliverableUpdate(testPeer, 0)
	r.settle(t, l)
	wantPhases(t, r, phase{version, "failed", ""})
	return r, l
}

// TestManagerUndeliverableUpdateParity: what a QueryImage that found no
// image does to the queued update (dropUndeliverableUpdate,
// SoftwareUpdateManager.ts:2117-2141 at effbe2151).
func TestManagerUndeliverableUpdateParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:4053
	t.Run("keeps an applying update when not available is reported for its device with the old version", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		a := deliverOffer(t, r, 1)
		if !r.applyUpdate(a.Token(), 1) {
			t.Fatal("apply refused")
		}
		r.m.dropUndeliverableUpdate(testPeer, 0)
		out.want(t)
		wantPhases(t, r, phase{1, "progress", tokenHex(a)})
	})
	// OtaTest.ts:4074
	t.Run("fails a queued update on not available only while it waits for the query of a device below its target", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			what     string
			state    string
			reported uint32
			fails    bool
		}{
			{"announced", "announced", 0, true},
			{"queried before the announcement returned", "announcing", 0, true},
			{"reports the target version itself", "announced", 2, false},
			{"still queued", "queued", 0, false},
			{"the device follows an attempt", "progress", 0, false},
		} {
			t.Run(tc.what, func(t *testing.T) {
				t.Parallel()
				r := newManagerRig(t, nil)
				if tc.state != "queued" { // without announcements the update waits as queued
					l := r.interceptAnnouncements(func(int) (bool, error) { return tc.state == "announcing", nil })
					r.consentTo(t, 2)
					r.settle(t, l)
				} else {
					r.consentTo(t, 2)
				}
				if tc.state == "progress" {
					reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
				}
				if got := r.phases(); len(got) != 1 || got[0].state != tc.state {
					t.Fatalf("phases %+v before the query, want %s", got, tc.state)
				}
				r.m.dropUndeliverableUpdate(testPeer, tc.reported)
				want := tc.state
				if tc.fails {
					want = "failed"
				}
				if got := r.phases(); len(got) != 1 || got[0].state != want {
					t.Fatalf("phases %+v, want %s", got, want)
				}
			})
		}
	})
	// OtaTest.ts:5031
	t.Run("keeps the queued update when the node reports a version its cached state does not show yet", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.force(t, 2)
		r.settle(t, l)
		r.m.dropUndeliverableUpdate(testPeer, 1)
		wantPhases(t, r, phase{2, "announced", ""})
	})
}

// TestManagerFailedUpdateLifeParity: 24 hours long a failed update stays in
// its place with its consent, silently (SoftwareUpdateManager.ts:1142-1214 at
// effbe2151).
func TestManagerFailedUpdateLifeParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:4198
	t.Run("drops a failed update with its consent 24 hours after it failed", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		r.elapse(t, l, 23*time.Hour)
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
		r.elapse(t, l, 2*time.Hour)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:4216
	t.Run("does not announce a failed update again when the update the node revived is reset", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		a := deliverOffer(t, r, 1)
		wantPhases(t, r, phase{1, "progress", tokenHex(a)})
		report(r, a, mattercore.OTAUpdateCancelled)
		wantPhases(t, r, phase{1, "failed", ""})
		r.elapse(t, l, time.Hour)
		wantAnnouncements(t, l, 1)
	})
	// OtaTest.ts:4235
	t.Run("keeps a new consent for a failed update given while the node cannot be updated", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		r.setApplicable(false)
		if r.consentTo(t, 1) {
			t.Fatal("the update of a node that cannot be updated reported queued")
		}
		r.setApplicable(true)
		wantPhases(t, r, phase{1, "queued", ""})
		r.elapse(t, l, 25*time.Hour)
		if !r.m.HasConsent(testPeer, 1) {
			t.Fatal("the new consent expired with the failure of the old one")
		}
	})
	// OtaTest.ts:4260
	t.Run("announces a failed update again for a new consent", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		r.consentTo(t, 1)
		r.settle(t, l)
		wantAnnouncements(t, l, 2)
	})
	// OtaTest.ts:4383
	t.Run("counts the 24 hours of a failed update from its first failure", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		r.elapse(t, l, 20*time.Hour)
		reportStatus(t, r, 1, mattercore.OTAUpdateApplying) // the node tried once more on its own
		r.restartAt(t, l, 0)
		wantPhases(t, r, phase{1, "failed", ""})
		if !r.m.HasConsent(testPeer, 1) {
			t.Fatal("the second failure dropped the consent")
		}
		r.elapse(t, l, 5*time.Hour)
		if r.m.HasConsent(testPeer, 1) {
			t.Fatal("the second failure started the 24 hours anew")
		}
	})
	// OtaTest.ts:4400
	t.Run("cancels a failed update without reporting it as failed again", func(t *testing.T) {
		t.Parallel()
		r, _ := failedRig(t, 1, nil)
		out := r.outcomes()
		r.removeConsent(t, 1)
		out.want(t)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:4422
	t.Run("reports a failed update once, also when the update the node revived fails again or is cancelled", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		out := r.outcomes()
		reportStatus(t, r, 1, mattercore.OTAUpdateApplying)
		r.restartAt(t, l, 0)
		wantPhases(t, r, phase{1, "failed", ""})
		deliverOffer(t, r, 1)
		r.removeConsent(t, 0)
		out.want(t)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:4441
	t.Run("returns a stalled update the node revived after a failure to failed and drops it after 24 hours", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		reportStatus(t, r, 1, mattercore.OTAUpdateDownloading)
		r.elapse(t, l, 25*time.Minute)
		wantPhases(t, r, phase{1, "failed", ""})
		if !r.m.HasConsent(testPeer, 1) {
			t.Fatal("the stall dropped the consent")
		}
		r.elapse(t, l, 24*time.Hour)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
		wantAnnouncements(t, l, 1)
	})
	// OtaTest.ts:4466
	t.Run("keeps a failed update and its consent when the consent for another version is removed", func(t *testing.T) {
		t.Parallel()
		r, _ := failedRig(t, 1, nil)
		r.removeConsent(t, 2)
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
		wantPhases(t, r, phase{1, "failed", ""})
	})
	// OtaTest.ts:5253
	t.Run("reports a failed update again when it fails after a new consent for its version", func(t *testing.T) {
		t.Parallel()
		r, l := failedRig(t, 1, nil)
		out := r.outcomes()
		reportStatus(t, r, 1, mattercore.OTAUpdateApplying)
		r.consentTo(t, 1)
		r.restartAt(t, l, 0)
		out.want(t, "failed")
	})
	// OtaTest.ts:6247
	t.Run("lists a failed update while the node retries it on its own", func(t *testing.T) {
		t.Parallel()
		r, _ := failedRig(t, 1, nil)
		if q := r.m.QueuedUpdates(); len(q) != 0 {
			t.Fatalf("queue %+v, want the failed update unlisted", q)
		}
		deliverOffer(t, r, 1)
		u := r.only(t)
		wantStatus(t, u, softwareupdate.PendingInProgress, mattercore.OTAUpdateQuerying)
		if u.TargetSoftwareVersion != 1 {
			t.Fatalf("listed target %d, want 1", u.TargetSoftwareVersion)
		}
	})
}

// firstAnswered answers the first announcement and leaves every later one
// open, so an update the manager announces again shows as announcing.
func firstAnswered(n int) (bool, error) { return n > 1, nil }

// TestManagerConsentDuringAnUpdateParity: the consent for another version
// given while the node follows an attempt takes effect when that update
// ends; an update only announced takes the version at once
// (#retarget, #storeConsent; SoftwareUpdateManager.ts:482-507, :1590-1625 at
// effbe2151).
func TestManagerConsentDuringAnUpdateParity(t *testing.T) {
	t.Parallel()
	// running is the common start: 1 underway at status, 2 consented on top,
	// the entry still on 1.
	running := func(t *testing.T, status mattercore.OTAUpdateStatus) (*managerRig, *announceLog, *outcomes, *mattercore.OTAUpdateAttempt) {
		t.Helper()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(firstAnswered)
		r.force(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		a := reportStatus(t, r, 1, status)
		r.consentTo(t, 2)
		wantPhases(t, r, phase{1, "progress", tokenHex(a)})
		return r, l, out, a
	}
	// OtaTest.ts:2109
	t.Run("moves an update whose apply did not take to the version consented while it applied", func(t *testing.T) {
		t.Parallel()
		r, l, out, _ := running(t, mattercore.OTAUpdateApplying)
		r.restartAt(t, l, 0)
		out.want(t, "failed")
		wantPhases(t, r, phase{2, "announcing", ""})
	})
	// OtaTest.ts:4329
	t.Run("moves an announced update to the version consented meanwhile and fails that version when it has no image", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(firstAnswered)
		r.force(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		r.consentTo(t, 2)
		wantConsentsAndTargets(t, r, []uint32{2}, []uint32{2})
		r.settle(t, l)
		r.m.dropUndeliverableUpdate(testPeer, 0)
		r.settle(t, l)
		wantPhases(t, r, phase{2, "failed", ""})
		out.want(t, "failed")
		wantAnnouncements(t, l, 2)
	})
	// OtaTest.ts:4345
	t.Run("moves an update whose transfer was cancelled to the version consented while it ran", func(t *testing.T) {
		t.Parallel()
		r, l, out, a := running(t, mattercore.OTAUpdateDownloading)
		report(r, a, mattercore.OTAUpdateCancelled)
		r.settle(t, l)
		wantPhases(t, r, phase{2, "announcing", ""})
		out.want(t)
	})
	// OtaTest.ts:4364
	t.Run("queues the version consented while an update ran once that update is done", func(t *testing.T) {
		t.Parallel()
		r, l, out, a := running(t, mattercore.OTAUpdateDownloading)
		applied(r, a, 1)
		r.settle(t, l)
		wantPhases(t, r, phase{2, "announcing", ""})
		out.want(t, "done")
	})
	// OtaTest.ts:5184
	t.Run("ignores a late Done of a completed update while the next update of the node runs", func(t *testing.T) {
		t.Parallel()
		r, _, out, first := running(t, mattercore.OTAUpdateDownloading)
		applied(r, first, 1)
		next := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		applied(r, first, 1)
		wantPhases(t, r, phase{2, "progress", tokenHex(next)})
		out.want(t, "done")
	})
}

// TestManagerRestartBeforeTheApplyParity: a restart into the old version
// before the node applied is a retry, not a failure (#onSoftwareVersionChanged,
// SoftwareUpdateManager.ts:1035-1089 at effbe2151), and an offer of another
// version than the queued update's never moves it (#linkAttempt).
func TestManagerRestartBeforeTheApplyParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:5432
	t.Run("resets an update to queued, without a failure, when the node restarts into its old version before it applies", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		reportStatus(t, r, 1, mattercore.OTAUpdateWaitForApply)
		r.restartAt(t, l, 0)
		out.want(t)
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
		wantPhases(t, r, phase{1, "announced", ""}) // reset, and announced again at once
		wantAnnouncements(t, l, 2)
	})
	// OtaTest.ts:5147
	t.Run("keeps the queued update and its consent when an offer of a lower version is cancelled or does not take", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, func(c *Config) { c.DelegateConsentToRequestor = true })
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 2)
		r.settle(t, l)
		out := r.outcomes()
		// The delegated consent is why an offer below the target exists.
		report(r, reportStatus(t, r, 1, mattercore.OTAUpdateDownloading), mattercore.OTAUpdateCancelled)
		r.settle(t, l)
		wantPhases(t, r, phase{2, "announced", ""})
		wantAnnouncements(t, l, 1)
		reportStatus(t, r, 1, mattercore.OTAUpdateApplying)
		r.restartAt(t, l, 0)
		out.want(t)
		wantConsentsAndTargets(t, r, []uint32{2}, []uint32{2})
		wantPhases(t, r, phase{2, "announced", ""}) // so the consent did not fail
	})
	// OtaTest.ts:4643
	t.Run("keeps the consent of an applying update and completes it when the node restarts into it", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.settle(t, l)
		out := r.outcomes()
		reportStatus(t, r, 1, mattercore.OTAUpdateApplying)
		r.removeConsent(t, 0)
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{1})
		r.m.onSoftwareVersionChanged(testPeer, 1, false)
		out.want(t, "done")
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
}

// setApplicable has the nodes applicable for updates, or present but not.
func (r *managerRig) setApplicable(applicable bool) {
	r.mu.Lock()
	r.notApplicable = !applicable
	r.mu.Unlock()
}

// removeConsent removes testPeer's consent for version, any for 0.
func (r *managerRig) removeConsent(t *testing.T, version uint32) {
	t.Helper()
	if err := r.m.RemoveConsent(testPeer, version); err != nil {
		t.Fatal(err)
	}
}
