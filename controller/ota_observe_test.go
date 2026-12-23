// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/node"
)

// updateEvents collects softwareupdate.Manager.Observe's events.
type updateEvents struct {
	mu     sync.Mutex
	events []softwareupdate.UpdateEvent
}

// add records ev; the statuses the provider reports (UpdateStatus) are
// left to the cases that count them (otaRig.record).
func (u *updateEvents) add(_ context.Context, ev softwareupdate.UpdateEvent) {
	if ev.Kind == softwareupdate.UpdateStatus {
		return
	}
	u.mu.Lock()
	u.events = append(u.events, ev)
	u.mu.Unlock()
}

func (u *updateEvents) snapshot() []softwareupdate.UpdateEvent {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.events)
}

func (u *updateEvents) kinds() []string {
	evs := u.snapshot()
	out := make([]string, len(evs))
	for i := range evs {
		out[i] = evs[i].Kind.String()
	}
	return out
}

func (u *updateEvents) has(k softwareupdate.UpdateEventKind) func() bool {
	return func() bool {
		return slices.ContainsFunc(u.snapshot(), func(e softwareupdate.UpdateEvent) bool { return e.Kind == k })
	}
}

// TestOTAObserveAppliedUpdate: the observer of a queued and applied
// update — consent, announcement, the BDX download, apply, the applied
// notification (OtaTest.ts:273 at effbe2151) — sees the consent, the
// update queued (#queueUpdate, SoftwareUpdateManager.ts:1266-1293 at
// effbe2151), its transfer started (the provider's Downloading at the
// BDX session start, OtaSoftwareUpdateProviderServer.ts:275-283), its
// progress (Go-only: the provider reads no value, :285), then the
// update applying and done (SoftwareUpdateManager.ts:2057-2064, and #dequeue
// :529-537), each for the device's peer and the target.
func TestOTAObserveAppliedUpdate(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	u := &updateEvents{}
	defer mgr.Observe(u.add)()
	tg := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
	r.run(t, func(ctx context.Context) error {
		_, err := mgr.AddUpdateConsent(ctx, r.peer(t), tg)
		return err
	})
	r.eventually(t, "the done event", u.has(softwareupdate.UpdateDone))
	// The transfer's progress events are throttled on the clock, so their
	// number varies: they are counted as one, and the last carries the
	// transfer's end (issue #714).
	if got, want := slices.Compact(u.kinds()), []string{"consent_changed", "queued", "transfer_started", "transfer_progress", "applying", "done"}; !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
	evs := u.snapshot()
	last := evs[slices.IndexFunc(evs, func(e softwareupdate.UpdateEvent) bool { return e.Kind == softwareupdate.UpdateApplying })-1]
	if last.Length == nil || last.Transferred != *last.Length {
		t.Errorf("last progress %d of %v, want the whole transfer", last.Transferred, last.Length)
	}
	p := r.peer(t)
	for _, e := range u.snapshot() {
		if e.Peer != p || e.Target.TargetSoftwareVersion != 2 || e.Err != nil {
			t.Errorf("event %+v", e)
		}
	}
	if !u.snapshot()[0].Consented {
		t.Error("the consent event does not report the consent held")
	}
}

// TestOTAObserveRemovedConsent: a forced update whose consent is removed
// before the device fetched anything is reported as the consent added,
// the update queued, the consent removed and the update failed as
// cancelled (removeConsent, SoftwareUpdateManager.ts:1670-1723 at
// effbe2151, its #dequeue with updateFailed at :1710).
func TestOTAObserveRemovedConsent(t *testing.T) {
	t.Parallel()
	r := newOTARigWith(t, nil, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota")})
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	u := &updateEvents{}
	defer mgr.Observe(u.add)()
	r.isolate(true)
	tg := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
	r.run(t, func(ctx context.Context) error { return mgr.ForceUpdate(ctx, r.peer(t), tg) })
	mgr.RemoveConsent(r.peer(t), 0)
	r.eventually(t, "the failed event", u.has(softwareupdate.UpdateFailed))
	r.isolate(false)
	evs := u.snapshot()
	if got, want := u.kinds(), []string{"consent_changed", "queued", "consent_changed", "failed"}; !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
	if !evs[0].Consented || evs[2].Consented || !errors.Is(evs[3].Err, softwareupdate.ErrUpdateCancelled) {
		t.Errorf("events %+v", evs)
	}
}

// TestOTACheckForUpdatesReportsTheCheck: the host's update check through
// the facade finds the stored newer image for the device and ends with
// one UpdateCheckFinished naming it.
func TestOTACheckForUpdatesReportsTheCheck(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	su := r.c.SoftwareUpdates()
	u := &updateEvents{}
	defer su.Observe(u.add)()
	r.run(t, func(ctx context.Context) error { return su.CheckForUpdates(ctx) })
	r.eventually(t, "the check's end", u.has(softwareupdate.UpdateCheckFinished))
	p := r.peer(t)
	for _, e := range u.snapshot() {
		if e.Kind != softwareupdate.UpdateCheckFinished {
			continue
		}
		if e.Err != nil || len(e.Updates) != 1 || e.Updates[0].Peer != p {
			t.Fatalf("check finished %+v, want one update for %v", e, p)
		}
	}
}
