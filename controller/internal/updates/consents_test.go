// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/clock/clocktest"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// memConsents is a ConsentStore in memory. Each Save records whether the
// manager's lock stayed held while it ran; while failSaves is positive, a
// Save fails, counts down and stores nothing.
type memConsents struct {
	mu        sync.Mutex
	stored    []softwareupdate.StoredConsent
	saves     int
	failSaves int
	// block, when set, holds each Save until it is closed; entered gets
	// a value when a Save starts.
	block, entered chan struct{}
	loadErr        error
	// loading, when set, runs once, after a Load has read what it returns.
	loading  func()
	m        *Manager
	underMgr bool
}

func (s *memConsents) Load(context.Context) ([]softwareupdate.StoredConsent, error) {
	s.mu.Lock()
	stored, err, loading := slices.Clone(s.stored), s.loadErr, s.loading
	s.loading = nil
	s.mu.Unlock()
	if loading != nil {
		loading()
	}
	return stored, err
}

func (s *memConsents) Save(_ context.Context, c []softwareupdate.StoredConsent) error {
	s.mu.Lock()
	m, block, entered := s.m, s.block, s.entered
	s.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if block != nil {
		<-block
	}
	// The lock may be held a moment by another goroutine of the manager;
	// held by the caller, it stays held while Save runs.
	held := false
	if m != nil {
		held = true
		for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); runtime.Gosched() {
			if m.mu.TryLock() {
				m.mu.Unlock()
				held = false
				break
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.failSaves > 0 {
		s.failSaves--
		return errSaveFailed
	}
	s.stored = slices.Clone(c)
	s.underMgr = s.underMgr || held
	return nil
}

var errSaveFailed = errors.New("save failed")

// failNext makes the next n saves fail.
func (s *memConsents) failNext(n int) {
	s.mu.Lock()
	s.failSaves = n
	s.mu.Unlock()
}

func (s *memConsents) snapshot() (stored []softwareupdate.StoredConsent, saves int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stored), s.saves
}

// persistRig runs managers one after the other over one consent store and
// one node, testPeer's: present, applicable on endpoint 0, the test
// product at version 0.
type persistRig struct {
	store *memConsents
	clock *clocktest.Fake
	mu    sync.Mutex
	gone  bool
	basic basicinfo.State
}

func newPersistRig() *persistRig {
	return &persistRig{
		store: &memConsents{},
		clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		basic: basicinfo.State{VendorId: 0xFFF1, ProductId: 0x8001},
	}
}

func (r *persistRig) nodeOf(p exchange.PeerAddress) (nodeView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p != testPeer || r.gone {
		return nodeView{}, false
	}
	basic, endpoint := r.basic, datatype.EndpointNumber(0)
	return nodeView{basic: &basic, endpoint: &endpoint}, true
}

// manager builds a manager over the rig, not started.
func (r *persistRig) manager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(Config{
		Registry: &client.Registry{}, Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}), Clock: r.clock,
		Consents: r.store, UpdateCheck: softwareupdate.CheckOnRequestOnly(), Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	m.seams().node = r.nodeOf
	m.seams().announce = func(context.Context, exchange.PeerAddress, datatype.EndpointNumber) error { return nil }
	r.store.mu.Lock()
	r.store.m = m
	r.store.mu.Unlock()
	t.Cleanup(m.Close)
	return m
}

// start builds a manager over the rig and starts it.
func (r *persistRig) start(t *testing.T) *Manager {
	t.Helper()
	m := r.manager(t)
	m.Start()
	return m
}

func storedTarget(version uint32) softwareupdate.Target {
	return softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: version}
}

func addConsent(t *testing.T, m *Manager, version uint32) {
	t.Helper()
	if _, err := m.AddUpdateConsent(context.Background(), testPeer, storedTarget(version)); err != nil {
		t.Fatal(err)
	}
}

// failUpdate fails testPeer's queued update, as a reboot below the target
// does.
func failUpdate(t *testing.T, m *Manager) {
	t.Helper()
	m.mu.Lock()
	e := m.entryOfLocked(testPeer)
	if e == nil {
		m.mu.Unlock()
		t.Fatal("no queued update to fail")
	}
	m.failUpdateLocked(e)
	m.unlock()
}

// TestConsentsSurviveARestart (#705): a consent given to one manager is
// restored by the next, its update queued again; the stored record is
// matter.js's UpdateConsent (peer, target, failedAt).
func TestConsentsSurviveARestart(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m1 := r.start(t)
	addConsent(t, m1, 2)
	m1.Close()
	stored, _ := r.store.snapshot()
	if len(stored) != 1 || stored[0].Peer != testPeer || stored[0].Target.TargetSoftwareVersion != 2 || !stored[0].FailedAt.IsZero() {
		t.Fatalf("stored %+v, want testPeer's consent to version 2", stored)
	}
	m2 := r.start(t)
	if !m2.HasConsent(testPeer, 2) {
		t.Fatal("the restarted manager holds no consent to version 2")
	}
	m2.mu.Lock()
	e := m2.entryOfLocked(testPeer)
	m2.mu.Unlock()
	if e == nil || e.TargetSoftwareVersion != 2 {
		t.Fatalf("queued %+v after the restart, want the update to version 2", e)
	}
}

// TestConsentsFailedKeepsItsRetention (#705): a failed consent is stored
// with failedAt; restored, it keeps it and expires 24 hours after the
// failure, not after the restart — and the expiry is saved.
func TestConsentsFailedKeepsItsRetention(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m1 := r.start(t)
	addConsent(t, m1, 2)
	failedAt := r.clock.Now()
	failUpdate(t, m1)
	m1.Close()
	stored, _ := r.store.snapshot()
	if len(stored) != 1 || !stored[0].FailedAt.Equal(failedAt) {
		t.Fatalf("stored %+v, want the consent failed at %v", stored, failedAt)
	}
	r.clock.Advance(20 * time.Hour)
	m2 := r.start(t)
	if !m2.HasConsent(testPeer, 2) {
		t.Fatal("the failed consent was not restored within its retention")
	}
	m2.mu.Lock()
	failed := m2.consents[testPeer].failedAt
	m2.mu.Unlock()
	if !failed.Equal(failedAt) {
		t.Fatalf("restored failedAt %v, want %v", failed, failedAt)
	}
	r.clock.Advance(4*time.Hour + time.Minute)
	if m2.HasConsent(testPeer, 0) {
		t.Fatal("the restored failed consent outlived 24 hours after its failure")
	}
	if stored, _ := r.store.snapshot(); len(stored) != 0 {
		t.Fatalf("stored %+v after the expiry, want none", stored)
	}
}

// TestConsentsExpiredRetentionNotRestored (#705): a failed consent whose
// retention ended while the manager was down is not restored.
func TestConsentsExpiredRetentionNotRestored(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m1 := r.start(t)
	addConsent(t, m1, 2)
	failUpdate(t, m1)
	m1.Close()
	r.clock.Advance(25 * time.Hour)
	m2 := r.start(t)
	if m2.HasConsent(testPeer, 0) {
		t.Fatal("a consent whose retention ended was restored")
	}
	if stored, _ := r.store.snapshot(); len(stored) != 0 {
		t.Fatalf("stored %+v, want the expired consent removed", stored)
	}
}

// TestConsentsRemovedNotRestored (#705): a removed consent is not
// restored.
func TestConsentsRemovedNotRestored(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m1 := r.start(t)
	addConsent(t, m1, 2)
	m1.RemoveConsent(testPeer, 0)
	m1.Close()
	if stored, _ := r.store.snapshot(); len(stored) != 0 {
		t.Fatalf("stored %+v after RemoveConsent, want none", stored)
	}
	if r.start(t).HasConsent(testPeer, 0) {
		t.Fatal("a removed consent was restored")
	}
}

// TestConsentsNodeRemovedDropsTheStoredConsent (#705): a node deleted from
// the fabric drops its stored consent, while the manager runs and when it
// left while the manager was down.
func TestConsentsNodeRemovedDropsTheStoredConsent(t *testing.T) {
	t.Parallel()
	t.Run("deleted while running", func(t *testing.T) {
		t.Parallel()
		r := newPersistRig()
		m := r.start(t)
		addConsent(t, m, 2)
		r.mu.Lock()
		r.gone = true
		r.mu.Unlock()
		m.NodeDeleted(testPeer)
		if stored, _ := r.store.snapshot(); len(stored) != 0 {
			t.Fatalf("stored %+v after NodeDeleted, want none", stored)
		}
	})
	t.Run("gone at the restart", func(t *testing.T) {
		t.Parallel()
		r := newPersistRig()
		m1 := r.start(t)
		addConsent(t, m1, 2)
		m1.Close()
		r.mu.Lock()
		r.gone = true
		r.mu.Unlock()
		if r.start(t).HasConsent(testPeer, 0) {
			t.Fatal("the consent of a node the registry no longer holds was restored")
		}
		if stored, _ := r.store.snapshot(); len(stored) != 0 {
			t.Fatalf("stored %+v, want the gone node's consent removed", stored)
		}
	})
}

// TestConsentsReachedVersionNotRestored (#705): a consent for a version the
// node runs by the restart is not restored, as a completed update drops
// it.
func TestConsentsReachedVersionNotRestored(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m1 := r.start(t)
	addConsent(t, m1, 2)
	m1.Close()
	r.mu.Lock()
	r.basic.SoftwareVersion = 2
	r.mu.Unlock()
	if r.start(t).HasConsent(testPeer, 0) {
		t.Fatal("a consent for the version the node runs was restored")
	}
}

// TestConsentsSavedOncePerChangeOffTheLock (#705): a consent given and the
// completion of its update, which drops the consent, are each saved once,
// neither with the manager's lock held.
func TestConsentsSavedOncePerChangeOffTheLock(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	_, base := r.store.snapshot()
	addConsent(t, m, 2)
	if _, n := r.store.snapshot(); n != base+1 {
		t.Fatalf("%d saves for one consent, want 1", n-base)
	}
	m.mu.Lock()
	e := m.entryOfLocked(testPeer)
	m.completeUpdateLocked(e, 2)
	m.unlock()
	stored, n := r.store.snapshot()
	if n != base+2 || len(stored) != 0 {
		t.Fatalf("after the update was done: %d saves, stored %+v; want 2 saves, none stored", n-base, stored)
	}
	r.store.mu.Lock()
	under := r.store.underMgr
	r.store.mu.Unlock()
	if under {
		t.Fatal("a save ran with the manager's lock held")
	}
}

// TestConsentsLoadFailureSavesNothing (#705): when the stored consents
// cannot be loaded, the manager runs with its consents in memory and
// overwrites nothing.
func TestConsentsLoadFailureSavesNothing(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.store.loadErr = errors.New("unreadable")
	m := r.start(t)
	addConsent(t, m, 2)
	if !m.HasConsent(testPeer, 2) {
		t.Fatal("the consent was not taken in memory")
	}
	if _, n := r.store.snapshot(); n != 0 {
		t.Fatalf("%d saves after a failed load, want 0", n)
	}
}

// TestConsentsGivenBeforeStartWin (#705): a consent given before Start is
// not overwritten by a stored one, and the stored set is replaced once
// the stored ones are loaded, not before.
func TestConsentsGivenBeforeStartWin(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(3)}}
	m := r.manager(t)
	addConsent(t, m, 2)
	if stored, n := r.store.snapshot(); n != 0 || len(stored) != 1 || stored[0].Target.TargetSoftwareVersion != 3 {
		t.Fatalf("before Start: %d saves, stored %+v; want none, the stored consent to 3", n, stored)
	}
	m.Start()
	if !m.HasConsent(testPeer, 2) {
		t.Fatal("the consent given before Start was replaced")
	}
	if stored, _ := r.store.snapshot(); len(stored) != 1 || stored[0].Target.TargetSoftwareVersion != 2 {
		t.Fatalf("stored %+v after Start, want the consent to 2", stored)
	}
}

// awaitFailedSave waits until the failing save has failed and the manager
// has handled the failure: the save may run on a goroutine of the manager
// that took the change's snapshot, so the operation can return before it.
// The failure is handled under saveMu, which the failing Save holds.
func awaitFailedSave(t *testing.T, s *memConsents, m *Manager) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; runtime.Gosched() {
		s.mu.Lock()
		pending := s.failSaves
		s.mu.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no save failed")
		}
	}
	m.saveMu.Lock()
	m.saveMu.Unlock() //nolint:staticcheck,gocritic // an empty critical section: waits for the save under way
}

// awaitStored waits until the stored consents satisfy ok: the save of an
// operation may run on a goroutine of the manager that took its snapshot.
func awaitStored(t *testing.T, s *memConsents, ok func([]softwareupdate.StoredConsent) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; runtime.Gosched() {
		stored, _ := s.snapshot()
		if ok(stored) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stored %+v", stored)
		}
	}
}

// otherPeer is a peer the rig has no node for; NodeDeleted of it is an
// operation that changes no consent.
var otherPeer = exchange.PeerAddress{FabricIndex: 1, NodeID: 0x99}

// TestConsentsSaveFailureRetriedByTheNextOperation (#705): a failed save
// leaves the consents unsaved, and the next operation of the manager saves
// them — a given consent as a revoked one, which a restart then does not
// bring back.
func TestConsentsSaveFailureRetriedByTheNextOperation(t *testing.T) {
	t.Parallel()
	t.Run("given", func(t *testing.T) {
		t.Parallel()
		r := newPersistRig()
		m := r.start(t)
		r.store.failNext(1)
		addConsent(t, m, 2)
		awaitFailedSave(t, r.store, m)
		m.NodeDeleted(otherPeer)
		awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool {
			return len(stored) == 1 && stored[0].Target.TargetSoftwareVersion == 2
		})
	})
	t.Run("revoked", func(t *testing.T) {
		t.Parallel()
		r := newPersistRig()
		m1 := r.start(t)
		addConsent(t, m1, 2)
		r.store.failNext(1)
		m1.RemoveConsent(testPeer, 0)
		awaitFailedSave(t, r.store, m1)
		m1.NodeDeleted(otherPeer)
		awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool { return len(stored) == 0 })
		m1.Close()
		if r.start(t).HasConsent(testPeer, 0) {
			t.Fatal("the revoked consent came back after a restart")
		}
	})
	t.Run("no retry after Close", func(t *testing.T) {
		t.Parallel()
		r := newPersistRig()
		m := r.start(t)
		r.store.failNext(1)
		addConsent(t, m, 2)
		m.Close()
		_, base := r.store.snapshot()
		m.NodeDeleted(otherPeer)
		m.RemoveConsent(testPeer, 0)
		if _, n := r.store.snapshot(); n != base {
			t.Fatalf("%d saves after Close, want none", n-base)
		}
	})
}

// TestConsentsRemovedBeforeStartNotRestored (#705): a consent removed
// before Start — by RemoveConsent, of its version or of every one, or by
// NodeDeleted — is not restored by Start, and the store loses it; a
// RemoveConsent of another version keeps it.
func TestConsentsRemovedBeforeStartNotRestored(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		remove   func(m *Manager)
		restored bool
	}{
		{"RemoveConsent of every version", func(m *Manager) { m.RemoveConsent(testPeer, 0) }, false},
		{"RemoveConsent of its version", func(m *Manager) { m.RemoveConsent(testPeer, 2) }, false},
		{"RemoveConsent of another version", func(m *Manager) { m.RemoveConsent(testPeer, 3) }, true},
		{"NodeDeleted", func(m *Manager) { m.NodeDeleted(testPeer) }, false},
		{"NodeDeleted of another peer", func(m *Manager) { m.NodeDeleted(otherPeer) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
			m := r.manager(t)
			tc.remove(m)
			m.Start()
			if got := m.HasConsent(testPeer, 2); got != tc.restored {
				t.Fatalf("consent restored %v, want %v", got, tc.restored)
			}
			stored, _ := r.store.snapshot()
			if (len(stored) == 1) != tc.restored {
				t.Fatalf("stored %+v after Start, restored %v", stored, tc.restored)
			}
			m.mu.Lock()
			left := m.removedUnread
			m.mu.Unlock()
			if left != nil {
				t.Fatalf("the removals %v outlived Start", left)
			}
		})
	}
}

// TestConsentsOlderSnapshotNeverOverwritesANewer (#705): of two changes
// whose saves run out of order, the newer snapshot stays stored and the
// older one is not saved after it.
func TestConsentsOlderSnapshotNeverOverwritesANewer(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	_, base := r.store.snapshot()
	m.mu.Lock()
	m.consents[testPeer] = &consent{Target: storedTarget(2), peer: testPeer}
	m.consentsKept.dirty = true
	older := m.consentsKept.takeSaveLocked()
	m.consents[testPeer] = &consent{Target: storedTarget(3), peer: testPeer}
	m.consentsKept.dirty = true
	newer := m.consentsKept.takeSaveLocked()
	m.mu.Unlock()
	newer()
	older()
	stored, n := r.store.snapshot()
	if n != base+1 || len(stored) != 1 || stored[0].Target.TargetSoftwareVersion != 3 {
		t.Fatalf("%d saves, stored %+v; want one save of the consent to 3", n-base, stored)
	}
}

// TestConsentsNotSavedAfterClose (#705): a change after Close is not
// saved.
func TestConsentsNotSavedAfterClose(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	addConsent(t, m, 2)
	_, base := r.store.snapshot()
	m.Close()
	m.RemoveConsent(testPeer, 0)
	m.NodeDeleted(testPeer)
	if stored, n := r.store.snapshot(); n != base || len(stored) != 1 {
		t.Fatalf("after Close: %d saves, stored %+v; want none, the consent to 2 kept", n-base, stored)
	}
}

// TestConsentsCloseWaitsForASave (#705): Close returns only once a save
// under way has returned.
func TestConsentsCloseWaitsForASave(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	r.store.mu.Lock()
	r.store.block, r.store.entered = block, entered
	r.store.mu.Unlock()
	added := make(chan struct{})
	go func() {
		defer close(added)
		_, _ = m.AddUpdateConsent(context.Background(), testPeer, storedTarget(2))
	}()
	<-entered
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		m.Close()
	}()
	// Close marks the manager closed first; give it the chance to run on
	// to its end, which it must not reach while the save is held.
	for {
		m.mu.Lock()
		marked := m.closed
		m.mu.Unlock()
		if marked {
			break
		}
		runtime.Gosched()
	}
	for range 1000 {
		runtime.Gosched()
	}
	select {
	case <-closed:
		t.Fatal("Close returned while a save was under way")
	default:
	}
	close(block)
	<-closed
	<-added
	if stored, _ := r.store.snapshot(); len(stored) != 1 {
		t.Fatalf("stored %+v, want the consent the save under Close carried", stored)
	}
}

// setLoadErr makes Load fail with err, nil for not at all.
func (s *memConsents) setLoadErr(err error) {
	s.mu.Lock()
	s.loadErr = err
	s.mu.Unlock()
}

// storeEvents collects the store failures a manager reports.
func storeEvents(m *Manager) func() []error {
	var mu sync.Mutex
	var got []error
	m.tap(func(ev softwareupdate.UpdateEvent) {
		if ev.Kind == softwareupdate.UpdateConsentStoreFailed {
			mu.Lock()
			got = append(got, ev.Err)
			mu.Unlock()
		}
	})
	return func() []error {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// TestConsentsRemovedAfterAFailedLoadNotRestored: stored consents that could not
// be read count as not given, and one removed meanwhile does not come back: the
// host is told that the store still has it, the manager reads the store again —
// after a while, or as it closes — and takes it out.
func TestConsentsRemovedAfterAFailedLoadNotRestored(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		remove func(m *Manager) error
		again  func(r *persistRig, m *Manager)
	}{
		"RemoveConsent, read again after a while": {
			func(m *Manager) error { return m.RemoveConsent(testPeer, 2) },
			func(r *persistRig, _ *Manager) { r.clock.Advance(storeRetryFirst) },
		},
		"RemoveConsent, read again at Close": {
			func(m *Manager) error { return m.RemoveConsent(testPeer, 0) },
			func(_ *persistRig, m *Manager) { m.Close() },
		},
		"a node deleted": {
			func(m *Manager) error { m.NodeDeleted(testPeer); return softwareupdate.ErrConsentNotStored },
			func(r *persistRig, _ *Manager) { r.clock.Advance(storeRetryFirst) },
		},
		"its fabric dropped": {
			func(m *Manager) error {
				_ = providerPorts{m}.MatterDropFabric(context.Background(), testPeer.FabricIndex)
				return softwareupdate.ErrConsentNotStored
			},
			func(r *persistRig, _ *Manager) { r.clock.Advance(storeRetryFirst) },
		},
		"replaced and removed": {
			func(m *Manager) error {
				if _, err := m.AddUpdateConsent(context.Background(), testPeer, storedTarget(3)); err != nil {
					return err
				}
				return m.RemoveConsent(testPeer, 3)
			},
			func(r *persistRig, _ *Manager) { r.clock.Advance(storeRetryFirst) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			unreadable := errors.New("unreadable")
			r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
			r.store.setLoadErr(unreadable)
			m := r.manager(t)
			heard := storeEvents(m)
			m.Start()
			if m.HasConsent(testPeer, 0) {
				t.Fatal("a consent that could not be read counts as given")
			}
			if got := heard(); len(got) != 1 || !errors.Is(got[0], unreadable) {
				t.Errorf("the host heard %v, want the failed load once", got)
			}
			if err := tc.remove(m); !errors.Is(err, softwareupdate.ErrConsentNotStored) {
				t.Errorf("the removal = %v, want ErrConsentNotStored", err)
			}
			r.store.setLoadErr(nil)
			tc.again(r, m)
			awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool { return len(stored) == 0 })
			m.Close()
			if r.start(t).HasConsent(testPeer, 0) {
				t.Error("the removed consent came back")
			}
		})
	}
}

// TestConsentsReadOnceAtATime: the store is read again after a failure while the
// manager closes, which reads it as well. What the slower one read is old by then:
// it is not written back over a removal the store has taken.
func TestConsentsReadOnceAtATime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// meanwhile runs while the first read is under way.
		meanwhile func(t *testing.T, m *Manager)
	}{
		"removed before the manager closes": {func(t *testing.T, m *Manager) {
			t.Helper()
			if err := m.RemoveConsent(testPeer, 0); !errors.Is(err, softwareupdate.ErrConsentNotStored) {
				t.Errorf("RemoveConsent = %v, want ErrConsentNotStored while the stored consents are not read", err)
			}
			m.Close()
		}},
		"removed once they are read": {func(t *testing.T, m *Manager) {
			t.Helper()
			m.consentsKept.tryAgain() // as Close begins
			if err := m.RemoveConsent(testPeer, 0); err != nil {
				t.Errorf("RemoveConsent = %v", err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
			r.store.setLoadErr(errors.New("unreadable"))
			m := r.start(t)
			done := make(chan struct{})
			r.store.mu.Lock()
			r.store.loadErr = nil
			r.store.loading = func() {
				go func() {
					defer close(done)
					tc.meanwhile(t, m)
				}()
				// The other one has to wait for this read. Were it not to, it would
				// have the removal stored in the turns it gets here.
				for range 20_000 {
					runtime.Gosched()
					if stored, _ := r.store.snapshot(); len(stored) == 0 {
						return
					}
				}
			}
			r.store.mu.Unlock()
			r.clock.Advance(storeRetryFirst)
			<-done
			m.Close()
			if stored, _ := r.store.snapshot(); len(stored) != 0 {
				t.Errorf("stored %+v, want the consent gone", stored)
			}
			if r.start(t).HasConsent(testPeer, 0) {
				t.Error("the removed consent came back")
			}
		})
	}
}

// TestConsentsReadLate: a consent the store could not read at Start is the
// manager's once it can, its update queued; a consent the node is given after
// that replaces it in the store.
func TestConsentsReadLate(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
	r.store.setLoadErr(errors.New("unreadable"))
	m := r.start(t)
	r.clock.Advance(storeRetryFirst) // fails again
	m.work.Wait()
	r.store.setLoadErr(nil)
	if m.HasConsent(testPeer, 0) {
		t.Fatal("restored from an unreadable store")
	}
	// The second attempt comes after twice the time.
	eventually(t, "the consent was not restored", func() bool {
		r.clock.Advance(storeRetryFirst)
		return m.HasConsent(testPeer, 2)
	})
	if q := m.QueuedUpdates(); len(q) != 1 || q[0].TargetSoftwareVersion != 2 {
		t.Errorf("queued %+v, want the update consented to", q)
	}
	addConsent(t, m, 3)
	awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool {
		return len(stored) == 1 && stored[0].Target.TargetSoftwareVersion == 3
	})
}

// TestConsentsSaveFailureRetriedWithoutActivity: a removal the store refused is
// reported to who asked for it and to the observers, once, and saved later without
// another operation, or as the manager closes.
func TestConsentsSaveFailureRetriedWithoutActivity(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]func(r *persistRig, m *Manager){
		"after a while": func(r *persistRig, _ *Manager) {
			for range 3 {
				r.clock.Advance(storeRetryFirst)
			}
		},
		"at Close": func(_ *persistRig, m *Manager) { m.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			m := r.start(t)
			addConsent(t, m, 2)
			heard := storeEvents(m)
			// Every save until then: the removal is saved again as soon as another
			// change of the manager ends, of the announcement or of the removal itself.
			r.store.failNext(1 << 30)
			if err := m.RemoveConsent(testPeer, 0); !errors.Is(err, softwareupdate.ErrConsentNotStored) || !errors.Is(err, errSaveFailed) {
				t.Errorf("RemoveConsent = %v, want ErrConsentNotStored with the store's error", err)
			}
			if m.HasConsent(testPeer, 0) {
				t.Error("the consent holds although it was removed")
			}
			if got := heard(); len(got) != 1 || !errors.Is(got[0], errSaveFailed) {
				t.Errorf("the host heard %v, want the failed save once", got)
			}
			r.store.failNext(0)
			again(r, m)
			awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool { return len(stored) == 0 })
			if got := heard(); len(got) != 1 {
				t.Errorf("the host heard %v after the retry", got)
			}
		})
	}
}

// TestConsentsRemovalSavedByAnotherOperation: another operation that ends between the
// refused save of a removal and the answer to it saves the removal. RemoveConsent
// answers what the store has then.
func TestConsentsRemovalSavedByAnotherOperation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail   int
		want   error
		stored int
	}{
		"saved":         {fail: 1},
		"refused again": {fail: 1 << 30, want: softwareupdate.ErrConsentNotStored, stored: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			m := r.manager(t)
			// RemoveConsent closes the node's transfer after its own save.
			m.seams().disableTransfer = func(exchange.PeerAddress) error { m.mu.Lock(); m.unlock(); return nil }
			m.Start()
			addConsent(t, m, 2)
			r.store.failNext(tc.fail)
			if err := m.RemoveConsent(testPeer, 0); !errors.Is(err, tc.want) || tc.want == nil && err != nil {
				t.Errorf("RemoveConsent = %v, want %v", err, tc.want)
			}
			if stored, _ := r.store.snapshot(); len(stored) != tc.stored {
				t.Errorf("stored %+v, want %d consents", stored, tc.stored)
			}
		})
	}
}

// TestConsentsSaveUnderWayAtClose: a save the store refuses while the manager
// closes is tried once more before Close returns, although it was still under way
// as Close began.
func TestConsentsSaveUnderWayAtClose(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	addConsent(t, m, 2)
	m.work.Wait()
	block, entered := make(chan struct{}), make(chan struct{}, 8)
	r.store.failNext(1)
	r.store.mu.Lock()
	r.store.block, r.store.entered = block, entered
	r.store.mu.Unlock()
	removed := make(chan struct{})
	go func() { defer close(removed); _ = m.RemoveConsent(testPeer, 0) }()
	<-entered
	closed := make(chan struct{})
	go func() { defer close(closed); m.Close() }()
	eventually(t, "Close did not begin", func() bool { return m.closedErr() != nil })
	close(block)
	<-closed
	if stored, _ := r.store.snapshot(); len(stored) != 0 {
		t.Errorf("stored %+v after Close, want the consent gone", stored)
	}
	<-removed
}

// TestConsentsStoreThatStaysBroken: a store that refuses for good is tried less and
// less often, and reported once.
func TestConsentsStoreThatStaysBroken(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	heard := storeEvents(m)
	r.store.failNext(1 << 30)
	addConsent(t, m, 2)
	if err := m.RemoveConsent(testPeer, 0); err == nil { // leaves nothing queued
		t.Fatal("stored")
	}
	_, base := r.store.snapshot()
	for range 24 * 60 {
		r.clock.Advance(time.Minute)
		m.work.Wait()
	}
	if _, n := r.store.snapshot(); n-base < 20 || n-base > 40 {
		t.Errorf("%d attempts in a day, want about one an hour", n-base)
	}
	if got := heard(); len(got) != 1 {
		t.Errorf("reported %d times", len(got))
	}
}

// TestConsentsUnreadableStoreOverwritten: a stored record that is no consents counts
// as none, is reported and overwritten, and a RemoveConsent after that reports no
// error.
func TestConsentsUnreadableStoreOverwritten(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
	r.store.setLoadErr(fmt.Errorf("%w: garbage", softwareupdate.ErrConsentsUnreadable))
	m := r.manager(t)
	heard := storeEvents(m)
	m.Start()
	if stored, _ := r.store.snapshot(); len(stored) != 0 || m.HasConsent(testPeer, 0) {
		t.Errorf("stored %+v, want the record replaced and no consent", stored)
	}
	if got := heard(); len(got) != 1 || !errors.Is(got[0], softwareupdate.ErrConsentsUnreadable) {
		t.Errorf("the host heard %v", got)
	}
	if err := m.RemoveConsent(testPeer, 0); err != nil {
		t.Errorf("RemoveConsent = %v over a store that works", err)
	}
}

// TestConsentsOfAStoreThatCannotBeWritten: stored consents count once the store took
// a write of this manager: before, a removal could not be stored either. They are not
// lost: they count as soon as it does, but for what was removed meanwhile.
func TestConsentsOfAStoreThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	for name, removed := range map[string]bool{"kept": false, "removed meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPersistRig()
			r.store.stored = []softwareupdate.StoredConsent{{Peer: testPeer, Target: storedTarget(2)}}
			r.store.failNext(1)
			m := r.manager(t)
			heard := storeEvents(m)
			m.Start()
			if m.HasConsent(testPeer, 0) || len(m.QueuedUpdates()) != 0 {
				t.Error("a stored consent counts though the store refuses writes")
			}
			if got := heard(); len(got) != 1 || !errors.Is(got[0], errSaveFailed) {
				t.Errorf("the host heard %v, want the refused write", got)
			}
			if removed {
				if err := m.RemoveConsent(testPeer, 0); !errors.Is(err, softwareupdate.ErrConsentNotStored) {
					t.Errorf("RemoveConsent = %v", err)
				}
			}
			r.clock.Advance(storeRetryFirst)
			m.work.Wait()
			if got := m.HasConsent(testPeer, 2); got == removed {
				t.Errorf("once the store works the consent counts: %t", got)
			}
			if stored, _ := r.store.snapshot(); (len(stored) == 1) == removed {
				t.Errorf("stored %+v", stored)
			}
		})
	}
}

// TestConsentsGivenBesideAFailedConfirmationAreStored: a consent given before
// the stored ones are read is stored although the save that was to confirm
// both failed and the store has none by the next read.
func TestConsentsGivenBesideAFailedConfirmationAreStored(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.store.stored = []softwareupdate.StoredConsent{{Peer: otherPeer, Target: storedTarget(3)}}
	m := r.manager(t)
	m.seams().node = func(p exchange.PeerAddress) (nodeView, bool) {
		if p == otherPeer {
			p = testPeer
		}
		return r.nodeOf(p)
	}
	addConsent(t, m, 2)
	r.store.failNext(1)
	m.Start()
	awaitFailedSave(t, r.store, m)
	r.store.mu.Lock()
	r.store.stored = nil
	r.store.mu.Unlock()
	r.clock.Advance(storeRetryMost)
	awaitStored(t, r.store, func(stored []softwareupdate.StoredConsent) bool {
		return len(stored) == 1 && stored[0].Peer == testPeer && stored[0].Target.TargetSoftwareVersion == 2
	})
}

// TestConsentsWithNoneStoredWriteNothing: a start without a stored consent does not
// write.
func TestConsentsWithNoneStoredWriteNothing(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	r.start(t)
	if _, n := r.store.snapshot(); n != 0 {
		t.Errorf("%d writes", n)
	}
}
