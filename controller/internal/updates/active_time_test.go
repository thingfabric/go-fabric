// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"testing"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// slowUpdate is a rig in which testPeer's download moves by a byte per queue
// check while secondPeer waits for its turn.
func slowUpdate(t *testing.T) (*managerRig, *announceLog, func(time.Duration)) {
	t.Helper()
	r := newManagerRig(t, nil)
	r.addSecondPeer()
	f := &fakeTransfer{}
	l := r.interceptAnnouncements(answered)
	r.consentTo(t, 2)
	r.settle(t, l)
	r.withTransfer(f)
	reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
	r.secondConsentsTo(t, 2)
	r.settle(t, l)
	return r, l, func(d time.Duration) {
		for ; d > 0; d -= queueCheckInterval {
			f.add(1)
			r.advance(queueCheckInterval)
			r.settle(t, l)
		}
	}
}

// TestSlowUpdateLeavesTheQueue: an update holds the queue for two hours at
// most. The next node is announced to then, and the slow one's transfer goes
// on beside it.
func TestSlowUpdateLeavesTheQueue(t *testing.T) {
	t.Parallel()
	r, l, moving := slowUpdate(t)
	moving(maxActiveTime - queueCheckInterval)
	wantAnnouncedTo(t, l, testPeer)
	moving(2 * queueCheckInterval)
	wantAnnouncedTo(t, l, testPeer, secondPeer)
	for _, u := range r.m.QueuedUpdates() {
		if u.Peer == testPeer {
			wantStatus(t, u, softwareupdate.PendingInProgress, mattercore.OTAUpdateDownloading)
		}
	}
}

// TestSlowUpdateHasOneTurn: a node that asks anew while it updates does not
// begin its two hours again.
func TestSlowUpdateHasOneTurn(t *testing.T) {
	t.Parallel()
	r, l, moving := slowUpdate(t)
	moving(maxActiveTime / 2)
	reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
	moving(maxActiveTime/2 + queueCheckInterval)
	wantAnnouncedTo(t, l, testPeer, secondPeer)
}

// TestSlowUpdateAloneIsStillWatched: with no other update to start, the checks
// go on, so a transfer that stops after its two hours is reset as any other.
func TestSlowUpdateAloneIsStillWatched(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	f := &fakeTransfer{}
	r.withTransfer(f)
	r.downloading(t)
	for d := time.Duration(0); d < maxActiveTime+time.Hour; d += queueCheckInterval {
		f.add(1)
		r.advance(queueCheckInterval)
	}
	wantStatus(t, r.only(t), softwareupdate.PendingInProgress, mattercore.OTAUpdateDownloading)
	r.advance(softwareupdate.ProgressTimeout + 2*queueCheckInterval)
	if u := r.only(t); u.LastProgressStatus == nil || *u.LastProgressStatus != mattercore.OTAUpdateUnknown {
		t.Fatalf("entry %+v, want it reset once its transfer stopped", u)
	}
}
