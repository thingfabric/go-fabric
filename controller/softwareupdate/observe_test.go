// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package softwareupdate

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
)

// eventLog collects what Manager.Observe delivers.
type eventLog struct {
	mu     sync.Mutex
	events []UpdateEvent
}

func (l *eventLog) add(ev UpdateEvent) {
	l.mu.Lock()
	l.events = append(l.events, ev)
	l.mu.Unlock()
}

// await waits until n events arrived and returns them.
func (l *eventLog) await(t *testing.T, n int) []UpdateEvent {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		l.mu.Lock()
		got := append([]UpdateEvent(nil), l.events...)
		l.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				t.Fatalf("%d events %v, want %d", len(got), kinds(got), n)
			}
			return got
		}
		time.Sleep(time.Millisecond)
	}
}

func kinds(evs []UpdateEvent) []string {
	out := make([]string, len(evs))
	for i := range evs {
		out[i] = evs[i].Kind.String()
	}
	return out
}

func observe(t *testing.T, m *Manager) *eventLog {
	t.Helper()
	l := &eventLog{}
	t.Cleanup(m.Observe(l.add))
	return l
}

// observeExcept is observe without the events of the kinds skip.
func observeExcept(t *testing.T, m *Manager, skip ...UpdateEventKind) *eventLog {
	t.Helper()
	l := &eventLog{}
	t.Cleanup(m.Observe(func(ev UpdateEvent) {
		if !slices.Contains(skip, ev.Kind) {
			l.add(ev)
		}
	}))
	return l
}

// consentTo gives testPeer's applicable node the consent for tg, which
// queues its update (addUpdateConsent).
func consentTo(t *testing.T, m *Manager, tg Target) {
	t.Helper()
	if _, err := m.AddUpdateConsent(context.Background(), testPeer, tg); err != nil {
		t.Fatal(err)
	}
}

// TestObserveAppliedUpdate: an update whose attempt applies and is then
// applied is reported applying once — a retransmitted ApplyUpdateRequest
// reports Applying again (SoftwareUpdateManager.ts:1312-1318 at db021da0)
// — and then done, both with the queued target.
func TestObserveAppliedUpdate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observe(t, r.m)
		r.queue(2, nil)
		pp := providerPorts{r.m}
		a := deliverOffer(t, r, 2)
		for range 2 {
			if !pp.ApplyUpdate(context.Background(), testOTAPeer, a.Token(), 2, 0) {
				t.Fatal("the apply was refused")
			}
		}
		pp.UpdateApplied(testOTAPeer, a.Token(), 2)
		evs := l.await(t, 2)
		if evs[0].Kind != UpdateApplying || evs[1].Kind != UpdateDone {
			t.Fatalf("events %v, want applying, done", kinds(evs))
		}
		for _, e := range evs {
			if e.Peer != testPeer || e.Target.TargetSoftwareVersion != 2 || e.Err != nil {
				t.Errorf("event %+v", e)
			}
		}
	})
}

// TestObserveQueuedUpdateSequence: one update through #queueUpdate
// (:892-920) and the statuses of its attempts reports queued,
// transfer_started, applying, done — in that order, each once: queueing
// the same target again (the periodic re-check) reports nothing, and the
// Downloading of a retry after a BDX interruption (Cancelled resets the
// entry, the node queries again) does not report the transfer started a
// second time.
func TestObserveQueuedUpdateSequence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, UpdateConsentChanged)
		tg := Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
		consentTo(t, r.m, tg)
		consentTo(t, r.m, tg)
		pp := providerPorts{r.m}
		first := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		pp.ReportAttemptStatus(first, mattercore.OTAUpdateCancelled)
		retry := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		pp.ReportAttemptStatus(retry, mattercore.OTAUpdateWaitForApply)
		if !pp.ApplyUpdate(context.Background(), testOTAPeer, retry.Token(), 2, 0) {
			t.Fatal("the apply was refused")
		}
		pp.UpdateApplied(testOTAPeer, retry.Token(), 2)
		l.await(t, 4)
		synctest.Wait() // nothing more is emitted once the bubble settles
		evs := l.await(t, 4)
		want := []UpdateEventKind{UpdateQueued, UpdateTransferStarted, UpdateApplying, UpdateDone}
		if len(evs) != len(want) {
			t.Fatalf("events %v, want queued, transfer_started, applying, done", kinds(evs))
		}
		for i, e := range evs {
			if e.Kind != want[i] || e.Peer != testPeer || e.Target != tg || e.Err != nil {
				t.Errorf("event %d %+v, want %v", i, e, want[i])
			}
		}
	})
}

// TestObserveQueuedTargetReplaced: a queued entry not yet in progress
// that takes a different target (#queueUpdate's replacement, :907-914)
// reports queued again, with the new target; once in progress, a new
// target is skipped (:900-906) and reports nothing.
func TestObserveQueuedTargetReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, UpdateConsentChanged)
		t2 := Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
		t3 := t2
		t3.TargetSoftwareVersion = 3
		consentTo(t, r.m, t2)
		consentTo(t, r.m, t3)
		reportStatus(t, r, 3, mattercore.OTAUpdateDownloading)
		consentTo(t, r.m, t2)
		l.await(t, 3)
		synctest.Wait() // nothing more is emitted once the bubble settles
		evs := l.await(t, 3)
		if len(evs) != 3 || evs[0].Kind != UpdateQueued || evs[0].Target != t2 ||
			evs[1].Kind != UpdateQueued || evs[1].Target != t3 ||
			evs[2].Kind != UpdateTransferStarted || evs[2].Target != t3 {
			t.Fatalf("events %v (%+v), want queued v2, queued v3, transfer_started v3", kinds(evs), evs)
		}
	})
}

// TestObserveRemovedConsent: removing the consent of a queued update
// reports the consent gone, then the update failed as cancelled
// (removeConsent → #cancelUpdate, :1217-1232, :1091-1123).
func TestObserveRemovedConsent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observe(t, r.m)
		r.queue(2, nil)
		r.m.RemoveConsent(testPeer, 0)
		evs := l.await(t, 2)
		if evs[0].Kind != UpdateConsentChanged || evs[0].Consented || evs[0].Target.TargetSoftwareVersion != 2 {
			t.Errorf("first event %+v, want the consent removed", evs[0])
		}
		if evs[1].Kind != UpdateFailed || !errors.Is(evs[1].Err, ErrUpdateCancelled) || evs[1].Peer != testPeer {
			t.Errorf("second event %+v, want failed, cancelled", evs[1])
		}
		// No consent left: a second removal moves nothing.
		r.m.RemoveConsent(testPeer, 0)
		synctest.Wait() // nothing more is emitted once the bubble settles
		l.await(t, 2)
	})
}

// TestObserveFailedApply: a node that restarts below the target after
// Applying fails the update (#failAppliedUpdate, :875-880).
func TestObserveFailedApply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observe(t, r.m)
		r.queue(2, statusPtr(mattercore.OTAUpdateApplying))
		r.m.onSoftwareVersionChanged(testPeer, 1, true)
		evs := l.await(t, 1)
		if evs[0].Kind != UpdateFailed || !errors.Is(evs[0].Err, ErrNotApplied) || evs[0].Target.TargetSoftwareVersion != 2 {
			t.Fatalf("event %+v, want failed, not applied", evs[0])
		}
	})
}

// TestObserveCheckFinished: a check ends with check_finished, the nodes
// it found an update for (none here) and no error.
func TestObserveCheckFinished(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observe(t, r.m)
		if _, err := r.m.QueryUpdates(t.Context(), nil, true); err != nil {
			t.Fatal(err)
		}
		evs := l.await(t, 1)
		if evs[0].Kind != UpdateCheckFinished || len(evs[0].Updates) != 0 || evs[0].Err != nil || evs[0].Peer != (Peer{}) {
			t.Fatalf("event %+v", evs[0])
		}
	})
}

// TestObserveUnsubscribe: unsubscribe is idempotent and stops delivery;
// an observer may call back into the manager; Close delivers nothing
// after it.
func TestObserveUnsubscribe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		kept := &eventLog{}
		var queued int
		stopKept := r.m.Observe(func(ev UpdateEvent) {
			queued = len(r.m.QueuedUpdates()) // no deadlock: delivery holds no manager lock
			kept.add(ev)
		})
		gone := &eventLog{}
		unsubscribe := r.m.Observe(gone.add)
		unsubscribe()
		unsubscribe()
		r.queue(2, nil)
		r.m.RemoveConsent(testPeer, 0)
		kept.await(t, 2)
		if queued != 0 {
			t.Errorf("observer saw %d queued updates after the cancel", queued)
		}
		gone.await(t, 0)
		stopKept()
		r.m.Close()
		r.m.emit(UpdateEvent{Kind: UpdateDone})
		synctest.Wait() // nothing more is emitted once the bubble settles
		kept.await(t, 2)
	})
}

// TestUpdateEventKindNames: the kinds' names, as a UI shows them.
func TestUpdateEventKindNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := []string{"unknown", "available", "consent_changed", "check_finished", "applying", "done", "failed", "queued", "transfer_started", "unknown"}
		for k := range want {
			if got := UpdateEventKind(k).String(); got != want[k] {
				t.Errorf("kind %d: %q, want %q", k, got, want[k])
			}
		}
	})
}
