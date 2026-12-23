// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// eventLog collects what Manager.Observe delivers.
type eventLog struct {
	mu     sync.Mutex
	events []softwareupdate.UpdateEvent
	// statuses are the UpdateStatus events, kept apart from the update's
	// lifecycle the cases count.
	statuses []softwareupdate.UpdateEvent
}

func (l *eventLog) add(_ context.Context, ev softwareupdate.UpdateEvent) {
	l.mu.Lock()
	if ev.Kind == softwareupdate.UpdateStatus {
		l.statuses = append(l.statuses, ev)
	} else {
		l.events = append(l.events, ev)
	}
	l.mu.Unlock()
}

// await waits until n events arrived and returns them.
func (l *eventLog) await(t *testing.T, n int) []softwareupdate.UpdateEvent {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		l.mu.Lock()
		got := append([]softwareupdate.UpdateEvent(nil), l.events...)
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

func kinds(evs []softwareupdate.UpdateEvent) []string {
	out := make([]string, len(evs))
	for i := range evs {
		out[i] = evs[i].Kind.String()
	}
	return out
}

func observeEvents(t *testing.T, m *Manager) *eventLog {
	t.Helper()
	l := &eventLog{}
	t.Cleanup(m.Observe(l.add))
	return l
}

// observeExcept is observe without the events of the kinds skip.
func observeExcept(t *testing.T, m *Manager, skip ...softwareupdate.UpdateEventKind) *eventLog {
	t.Helper()
	l := &eventLog{}
	t.Cleanup(m.Observe(func(_ context.Context, ev softwareupdate.UpdateEvent) {
		if !slices.Contains(skip, ev.Kind) {
			l.add(context.Background(), ev)
		}
	}))
	return l
}

// consentTo gives testPeer's applicable node the consent for tg, which
// queues its update (addUpdateConsent).
func consentTo(t *testing.T, m *Manager, tg softwareupdate.Target) {
	t.Helper()
	if _, err := m.AddUpdateConsent(context.Background(), testPeer, tg); err != nil {
		t.Fatal(err)
	}
}

// TestObserveAppliedUpdate: an update whose attempt applies and is then
// applied is reported applying once — a retransmitted apply request
// reports Applying again (SoftwareUpdateManager.ts:2057-2064 at effbe2151)
// — and then done, both with the queued target.
func TestObserveAppliedUpdate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeEvents(t, r.m)
		r.queue(2, nil)
		pp := providerPorts{r.m}
		a := deliverOffer(t, r, 2)
		for range 2 {
			if !pp.ApplyUpdate(context.Background(), testOTAPeer, a.Token(), 2, 0) {
				t.Fatal("the apply was refused")
			}
		}
		pp.UpdateApplied(context.Background(), testOTAPeer, a.Token(), 2)
		evs := l.await(t, 2)
		if evs[0].Kind != softwareupdate.UpdateApplying || evs[1].Kind != softwareupdate.UpdateDone {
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
// (SoftwareUpdateManager.ts:1266-1293) and the statuses of its attempts
// reports queued, transfer_started, applying, done — in that order, each once:
// queueing the same target again (the periodic re-check) reports nothing, and
// the Downloading of a retry after a BDX interruption (Cancelled resets the
// entry, the node queries again) does not report the transfer started a second
// time.
func TestObserveQueuedUpdateSequence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		tg := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
		consentTo(t, r.m, tg)
		consentTo(t, r.m, tg)
		pp := providerPorts{r.m}
		first := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		pp.ReportAttemptStatus(context.Background(), first, mattercore.OTAUpdateCancelled)
		retry := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		pp.ReportAttemptStatus(context.Background(), retry, mattercore.OTAUpdateWaitForApply)
		if !pp.ApplyUpdate(context.Background(), testOTAPeer, retry.Token(), 2, 0) {
			t.Fatal("the apply was refused")
		}
		pp.UpdateApplied(context.Background(), testOTAPeer, retry.Token(), 2)
		l.await(t, 4)
		synctest.Wait() // nothing more is emitted once the bubble settles
		evs := l.await(t, 4)
		want := []softwareupdate.UpdateEventKind{softwareupdate.UpdateQueued, softwareupdate.UpdateTransferStarted, softwareupdate.UpdateApplying, softwareupdate.UpdateDone}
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

// TestObserveQueuedTargetReplaced: a queued entry not yet in progress that
// takes a different target (#retarget's replacement,
// SoftwareUpdateManager.ts:499-506) reports queued again, with the new target;
// once in progress, a new target is skipped (SoftwareUpdateManager.ts:488-490)
// and reports nothing.
func TestObserveQueuedTargetReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		t2 := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
		t3 := t2
		t3.TargetSoftwareVersion = 3
		consentTo(t, r.m, t2)
		consentTo(t, r.m, t3)
		reportStatus(t, r, 3, mattercore.OTAUpdateDownloading)
		consentTo(t, r.m, t2)
		l.await(t, 3)
		synctest.Wait() // nothing more is emitted once the bubble settles
		evs := l.await(t, 3)
		if len(evs) != 3 || evs[0].Kind != softwareupdate.UpdateQueued || evs[0].Target != t2 ||
			evs[1].Kind != softwareupdate.UpdateQueued || evs[1].Target != t3 ||
			evs[2].Kind != softwareupdate.UpdateTransferStarted || evs[2].Target != t3 {
			t.Fatalf("events %v (%+v), want queued v2, queued v3, transfer_started v3", kinds(evs), evs)
		}
	})
}

// TestObserveRemovedConsent: removing the consent of a queued update reports
// the consent gone, then the update failed as cancelled (removeConsent,
// SoftwareUpdateManager.ts:1670-1723, and its #dequeue,
// SoftwareUpdateManager.ts:1710).
func TestObserveRemovedConsent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeEvents(t, r.m)
		r.queue(2, nil)
		r.m.RemoveConsent(testPeer, 0)
		evs := l.await(t, 2)
		if evs[0].Kind != softwareupdate.UpdateConsentChanged || evs[0].Consented || evs[0].Target.TargetSoftwareVersion != 2 {
			t.Errorf("first event %+v, want the consent removed", evs[0])
		}
		if evs[1].Kind != softwareupdate.UpdateFailed || !errors.Is(evs[1].Err, softwareupdate.ErrUpdateCancelled) || evs[1].Peer != testPeer {
			t.Errorf("second event %+v, want failed, cancelled", evs[1])
		}
		// No consent left: a second removal moves nothing.
		r.m.RemoveConsent(testPeer, 0)
		synctest.Wait() // nothing more is emitted once the bubble settles
		l.await(t, 2)
	})
}

// TestObserveFailedApply: a node that restarts below the target after Applying
// fails the update (#failUpdate, SoftwareUpdateManager.ts:1063-1070).
func TestObserveFailedApply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeEvents(t, r.m)
		r.queue(2, statusPtr(mattercore.OTAUpdateApplying))
		r.m.onSoftwareVersionChanged(testPeer, 1, true)
		evs := l.await(t, 1)
		if evs[0].Kind != softwareupdate.UpdateFailed || !errors.Is(evs[0].Err, softwareupdate.ErrNotApplied) || evs[0].Target.TargetSoftwareVersion != 2 {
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
		l := observeEvents(t, r.m)
		if _, err := r.m.QueryUpdates(t.Context(), nil, true); err != nil {
			t.Fatal(err)
		}
		evs := l.await(t, 1)
		if evs[0].Kind != softwareupdate.UpdateCheckFinished || len(evs[0].Updates) != 0 || evs[0].Err != nil || evs[0].Peer != (exchange.PeerAddress{}) {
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
		stopKept := r.m.Observe(func(_ context.Context, ev softwareupdate.UpdateEvent) {
			queued = len(r.m.QueuedUpdates()) // no deadlock: delivery holds no manager lock
			kept.add(context.Background(), ev)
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
		r.m.obs.emit(softwareupdate.UpdateEvent{Kind: softwareupdate.UpdateDone})
		synctest.Wait() // nothing more is emitted once the bubble settles
		kept.await(t, 2)
	})
}

// TestUpdateEventKindNames: the kinds' names, as a UI shows them.
func TestUpdateEventKindNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := []string{"unknown", "available", "consent_changed", "check_finished", "applying", "done", "failed", "queued", "transfer_started", "status", "transfer_progress", "withdrawn", "consent_store_failed", "consent_store_works", "unknown"}
		for k := range want {
			if got := softwareupdate.UpdateEventKind(k).String(); got != want[k] {
				t.Errorf("kind %d: %q, want %q", k, got, want[k])
			}
		}
	})
}

// TestObserveEveryObserverGetsEveryEvent: a second observer beside the
// controller's (its trace observes first) gets every event the first gets,
// in the same order — the statuses the provider reports included, as
// UpdateStatus with the status and the attempt's version, which the
// manager's OnStatus hook delivered before. A panicking observer is logged
// and the others still run; a stopped one hears nothing more.
func TestObserveEveryObserverGetsEveryEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		first, second := &eventLog{}, &eventLog{}
		t.Cleanup(r.m.Observe(first.add))
		t.Cleanup(r.m.Observe(func(context.Context, softwareupdate.UpdateEvent) { panic("an observer's panic") }))
		var heard int
		var mu sync.Mutex
		stop := r.m.Observe(func(context.Context, softwareupdate.UpdateEvent) { mu.Lock(); heard++; mu.Unlock() })
		stop()
		stop()
		t.Cleanup(r.m.Observe(second.add))
		r.queue(2, nil)
		pp := providerPorts{r.m}
		a := deliverOffer(t, r, 2)
		if !pp.ApplyUpdate(context.Background(), testOTAPeer, a.Token(), 2, 0) {
			t.Fatal("the apply was refused")
		}
		pp.UpdateApplied(context.Background(), testOTAPeer, a.Token(), 2)
		synctest.Wait()
		first.mu.Lock()
		second.mu.Lock()
		defer first.mu.Unlock()
		defer second.mu.Unlock()
		if !slices.EqualFunc(first.events, second.events, sameEvent) || !slices.EqualFunc(first.statuses, second.statuses, sameEvent) {
			t.Fatalf("first observer %v %v, second %v %v", kinds(first.events), kinds(first.statuses), kinds(second.events), kinds(second.statuses))
		}
		if len(first.events) == 0 || first.events[len(first.events)-1].Kind != softwareupdate.UpdateDone {
			t.Fatalf("events %v, want the update done last", kinds(first.events))
		}
		last := first.statuses[len(first.statuses)-1]
		if last.Status != mattercore.OTAUpdateDone || last.Version != 2 || last.Peer != testPeer {
			t.Fatalf("last status %+v, want Done at version 2 of the test peer", last)
		}
		mu.Lock()
		defer mu.Unlock()
		if heard != 0 {
			t.Fatalf("a stopped observer heard %d events", heard)
		}
	})
}

func sameEvent(a, b softwareupdate.UpdateEvent) bool {
	return a.Kind == b.Kind && a.Peer == b.Peer && a.Target.TargetSoftwareVersion == b.Target.TargetSoftwareVersion && a.Status == b.Status && a.Version == b.Version
}
