// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package updates

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// memAvailable is an AvailableUpdateStore in memory.
type memAvailable struct {
	mu      sync.Mutex
	stored  []softwareupdate.AvailableUpdate
	saves   int
	loadErr error
	// failSaves fails the next saves, storing nothing.
	failSaves int
}

func (s *memAvailable) Load(context.Context) ([]softwareupdate.AvailableUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stored), s.loadErr
}

func (s *memAvailable) Save(_ context.Context, u []softwareupdate.AvailableUpdate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.failSaves > 0 {
		s.failSaves--
		return errSaveFailed
	}
	s.stored = slices.Clone(u)
	return nil
}

func (s *memAvailable) snapshot() (stored []softwareupdate.AvailableUpdate, saves int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stored), s.saves
}

// availableRig runs managers one after the other over one store of found
// updates, one image store and persistRig's node (testPeer, the test
// product at version 0).
type availableRig struct {
	*persistRig
	available *memAvailable
	images    *softwareupdate.Images
	// noBasic has the node's cache hold no Basic Information.
	noBasic bool
}

// node is persistRig's node, without Basic Information while noBasic.
func (r *availableRig) node(p exchange.PeerAddress) (nodeView, bool) {
	v, ok := r.nodeOf(p)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.noBasic {
		v.basic = nil
	}
	return v, ok
}

func newAvailableRig() *availableRig {
	return &availableRig{
		persistRig: newPersistRig(),
		available:  &memAvailable{},
		images:     softwareupdate.NewImages(softwareupdate.ImagesConfig{AllowUnverifiedLedgerImages: true}),
	}
}

// start builds a manager over the rig, recording its events as they are
// emitted, and starts it.
func (r *availableRig) start(t *testing.T) (*Manager, *kindLog) {
	t.Helper()
	m, err := New(Config{
		Registry: &client.Registry{}, Images: r.images, Clock: r.clock, AvailableUpdates: r.available,
		UpdateCheck: softwareupdate.CheckOnRequestOnly(), Logger: quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	m.node = r.node
	m.announce = func(context.Context, exchange.PeerAddress, datatype.EndpointNumber) error { return nil }
	t.Cleanup(m.Close)
	l := &kindLog{}
	m.emitted = l.add
	m.Start()
	return m, l
}

func (r *availableRig) setVersion(v uint32) {
	r.mu.Lock()
	r.basic.SoftwareVersion = v
	r.mu.Unlock()
}

// storeImage stores the test product's prod image of version.
func (r *availableRig) storeImage(t *testing.T, version uint32) string {
	t.Helper()
	image, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: version, SoftwareVersionString: fmt.Sprintf("v%d.0.0", version),
		Payload: bytes.Repeat([]byte{byte(version)}, 256),
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := r.images.Store(context.Background(), image, softwareupdate.ModeProd, nil)
	if err != nil {
		t.Fatal(err)
	}
	return st.Filename
}

// check runs the check of the test product for testPeer's node at
// version, as queryUpdates runs it for the node's product group.
func check(t *testing.T, m *Manager, version uint32) {
	t.Helper()
	checkScope(t, m, version, true)
}

// checkScope is check with the stored images (includeStored) or the
// ledgers only.
func checkScope(t *testing.T, m *Manager, version uint32, includeStored bool) {
	t.Helper()
	if _, err := m.checkProductForUpdates(context.Background(), 0xFFF1, 0x8001, version,
		[]prepared{{peer: testPeer, vendorID: 0xFFF1, productID: 0x8001, softwareVersion: version}}, includeStored); err != nil {
		t.Fatal(err)
	}
}

// kindLog collects a manager's events.
type kindLog struct {
	mu     sync.Mutex
	events []softwareupdate.UpdateEvent
}

func (l *kindLog) add(ev softwareupdate.UpdateEvent) {
	l.mu.Lock()
	l.events = append(l.events, ev)
	l.mu.Unlock()
}

// of are the events of kind delivered so far.
func (l *kindLog) of(kind softwareupdate.UpdateEventKind) []softwareupdate.UpdateEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []softwareupdate.UpdateEvent
	for i := range l.events {
		if l.events[i].Kind == kind {
			out = append(out, l.events[i])
		}
	}
	return out
}

// await returns the events of kind, failing unless there are n: the
// emitted seam records them on the emitting goroutine, so an operation's
// events are recorded when it returns.
func (l *kindLog) await(t *testing.T, kind softwareupdate.UpdateEventKind, n int) []softwareupdate.UpdateEvent {
	t.Helper()
	if got := l.of(kind); len(got) >= n {
		return got
	}
	t.Fatalf("%d %v events, want %d", len(l.of(kind)), kind, n)
	return nil
}

// TestAvailableUpdatesListedAndSaved (go-fabric#733): a check that finds
// an update lists it with the node's version and the check's time, and
// saves it; a later check that fails keeps it and records the failure, as
// matter.js keeps knownUpdates (SoftwareUpdateManager.ts:851-865 at
// db91886c); a successful check clears the failure.
func TestAvailableUpdatesListedAndSaved(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, l := r.start(t)
	r.storeImage(t, 2)
	check(t, m, 0)
	l.await(t, softwareupdate.UpdateAvailable, 1)
	found := r.clock.Now()
	got := m.AvailableUpdates()
	if len(got) != 1 || got[0].Peer != testPeer || got[0].Info.SoftwareVersion != 2 || got[0].NodeSoftwareVersion != 0 ||
		!got[0].CheckedAt.Equal(found) || !got[0].CheckFailedAt.IsZero() || got[0].CheckError != "" {
		t.Fatalf("AvailableUpdates = %+v, want testPeer's version 2 found at %v", got, found)
	}
	if stored, _ := r.available.snapshot(); !slices.Equal(stored, got) {
		t.Fatalf("stored %+v, want %+v", stored, got)
	}

	r.clock.Advance(time.Hour)
	m.productCheckFailedFor(0xFFF1, 0x8001, []prepared{{peer: testPeer}}, softwareupdate.ErrOTA)
	got = m.AvailableUpdates()
	if len(got) != 1 || got[0].Info.SoftwareVersion != 2 || !got[0].CheckedAt.Equal(found) ||
		!got[0].CheckFailedAt.Equal(r.clock.Now()) || got[0].CheckError != softwareupdate.ErrOTA.Error() {
		t.Fatalf("after a failed check %+v, want the update kept with the failure", got)
	}
	if stored, _ := r.available.snapshot(); !slices.Equal(stored, got) {
		t.Fatalf("stored %+v after the failed check, want %+v", stored, got)
	}
	if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
		t.Fatalf("%d withdrawn events after a failed check, want none", n)
	}

	check(t, m, 0)
	if got = m.AvailableUpdates(); len(got) != 1 || !got[0].CheckFailedAt.IsZero() || got[0].CheckError != "" || !got[0].CheckedAt.Equal(r.clock.Now()) {
		t.Fatalf("after a successful check %+v, want the failure cleared", got)
	}
}

// TestAvailableUpdatesEmptyCheckWithdraws (go-fabric#733): a successful
// check of the product that finds no update withdraws the node's update,
// reported as UpdateWithdrawn, where matter.js keeps it: its check returns
// early (SoftwareUpdateManager.ts:886-888 at db91886c). knownUpdates is set
// only after that return (SoftwareUpdateManager.ts:920 at db91886c).
func TestAvailableUpdatesEmptyCheckWithdraws(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, l := r.start(t)
	file := r.storeImage(t, 2)
	check(t, m, 0)
	if _, err := r.images.Delete(context.Background(), softwareupdate.DeleteOptions{Filename: file}); err != nil {
		t.Fatal(err)
	}
	check(t, m, 0)
	ev := l.await(t, softwareupdate.UpdateWithdrawn, 1)[0]
	if ev.Peer != testPeer || ev.Info.SoftwareVersion != 2 || ev.Target.TargetSoftwareVersion != 2 || ev.Target.ProductID != 0x8001 {
		t.Fatalf("withdrawn %+v, want testPeer's version 2", ev)
	}
	if got := m.AvailableUpdates(); len(got) != 0 {
		t.Fatalf("AvailableUpdates = %+v after an empty check, want none", got)
	}
	if stored, _ := r.available.snapshot(); len(stored) != 0 {
		t.Fatalf("stored %+v after an empty check, want none", stored)
	}
}

// TestAvailableUpdatesVersionReachedWithdraws (go-fabric#733): a node that
// reports a version below the update keeps it; one that runs its version
// has it withdrawn.
func TestAvailableUpdatesVersionReachedWithdraws(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, l := r.start(t)
	r.storeImage(t, 3)
	check(t, m, 0)
	m.versionReached(testPeer, 2)
	if got := m.AvailableUpdates(); len(got) != 1 {
		t.Fatalf("AvailableUpdates = %+v at version 2, want the update to 3 kept", got)
	}
	m.versionReached(testPeer, 3)
	if ev := l.await(t, softwareupdate.UpdateWithdrawn, 1)[0]; ev.Peer != testPeer || ev.Info.SoftwareVersion != 3 {
		t.Fatalf("withdrawn %+v, want testPeer's version 3", ev)
	}
	if got := m.AvailableUpdates(); len(got) != 0 {
		t.Fatalf("AvailableUpdates = %+v at version 3, want none", got)
	}
	if stored, _ := r.available.snapshot(); len(stored) != 0 {
		t.Fatalf("stored %+v, want none", stored)
	}
}

// TestAvailableUpdatesCompletionAndDeletionDropSilently (go-fabric#733):
// completion and deletion drop the update as matter.js drops knownUpdates
// (#completeUpdate, #forgetPeer), without UpdateWithdrawn.
func TestAvailableUpdatesCompletionAndDeletionDropSilently(t *testing.T) {
	t.Parallel()
	t.Run("completion", func(t *testing.T) {
		t.Parallel()
		r := newAvailableRig()
		m, l := r.start(t)
		r.storeImage(t, 2)
		check(t, m, 0)
		addConsent(t, m, 2)
		m.mu.Lock()
		e := m.entryOfLocked(testPeer)
		if e == nil {
			m.mu.Unlock()
			t.Fatal("no queued update")
		}
		m.completeUpdateLocked(e, 2)
		m.unlock()
		l.await(t, softwareupdate.UpdateDone, 1)
		if got := m.AvailableUpdates(); len(got) != 0 {
			t.Fatalf("AvailableUpdates = %+v after the update completed, want none", got)
		}
		if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
			t.Fatalf("%d withdrawn events at completion, want none", n)
		}
		if stored, _ := r.available.snapshot(); len(stored) != 0 {
			t.Fatalf("stored %+v, want none", stored)
		}
	})
	t.Run("deletion", func(t *testing.T) {
		t.Parallel()
		r := newAvailableRig()
		m, l := r.start(t)
		r.storeImage(t, 2)
		check(t, m, 0)
		m.NodeDeleted(testPeer)
		if got := m.AvailableUpdates(); len(got) != 0 {
			t.Fatalf("AvailableUpdates = %+v after NodeDeleted, want none", got)
		}
		if stored, _ := r.available.snapshot(); len(stored) != 0 {
			t.Fatalf("stored %+v, want none", stored)
		}
		if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
			t.Fatalf("%d withdrawn events at deletion, want none", n)
		}
	})
}

// TestAvailableUpdatesSurviveARestart (go-fabric#733): the next manager
// restores the stored updates at Start, without events; a node that moved
// to a version still below the update keeps it, one that runs its version
// by then, has left or changed its product has it dropped, and the store
// is rewritten without it.
func TestAvailableUpdatesSurviveARestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(r *availableRig)
		kept bool
	}{
		{name: "unchanged", kept: true},
		{name: "moved below the update", edit: func(r *availableRig) { r.setVersion(1) }, kept: true},
		{name: "no Basic Information cached", edit: func(r *availableRig) { r.mu.Lock(); r.noBasic = true; r.mu.Unlock() }, kept: true},
		{name: "runs the update's version", edit: func(r *availableRig) { r.setVersion(2) }},
		{name: "runs a higher version", edit: func(r *availableRig) { r.setVersion(5) }},
		{name: "node gone", edit: func(r *availableRig) { r.mu.Lock(); r.gone = true; r.mu.Unlock() }},
		{name: "other product", edit: func(r *availableRig) { r.mu.Lock(); r.basic.ProductId = 0x8002; r.mu.Unlock() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newAvailableRig()
			m1, _ := r.start(t)
			r.storeImage(t, 2)
			check(t, m1, 0)
			want := m1.AvailableUpdates()
			m1.Close()
			if tc.edit != nil {
				tc.edit(r)
			}
			m2, l := r.start(t)
			got := m2.AvailableUpdates()
			stored, _ := r.available.snapshot()
			if tc.kept {
				if !slices.Equal(got, want) || !slices.Equal(stored, want) {
					t.Fatalf("restored %+v, stored %+v; want %+v", got, stored, want)
				}
			} else if len(got) != 0 || len(stored) != 0 {
				t.Fatalf("restored %+v, stored %+v; want none", got, stored)
			}
			if n := len(l.of(softwareupdate.UpdateAvailable)) + len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
				t.Fatalf("%d available or withdrawn events at the restore, want none", n)
			}
		})
	}
}

// TestAvailableUpdatesLoadFailureSavesNothing (go-fabric#733): after a
// failed Load the manager keeps what it finds in memory and does not
// overwrite the stored updates.
func TestAvailableUpdatesLoadFailureSavesNothing(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	r.available.loadErr = errors.New("load failed")
	m, _ := r.start(t)
	r.storeImage(t, 2)
	check(t, m, 0)
	if got := m.AvailableUpdates(); len(got) != 1 {
		t.Fatalf("AvailableUpdates = %+v, want the update found", got)
	}
	if _, saves := r.available.snapshot(); saves != 0 {
		t.Fatalf("%d saves after a failed Load, want none", saves)
	}
}

// TestAvailableUpdatesWithoutStoreInMemory (go-fabric#733): without a
// store the updates are kept in memory only, as matter.js keeps them.
func TestAvailableUpdatesWithoutStoreInMemory(t *testing.T) {
	t.Parallel()
	r := newPersistRig()
	m := r.start(t)
	m.mu.Lock()
	m.foundLocked(testPeer, softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 2}, 0, true)
	m.unlock()
	if got := m.AvailableUpdates(); len(got) != 1 {
		t.Fatalf("AvailableUpdates = %+v, want the update", got)
	}
}

// TestAvailableUpdatesGetterRace (go-fabric#733): the getter runs beside
// the checks, the withdrawals and the saves (go test -race).
func TestAvailableUpdatesGetterRace(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, _ := r.start(t)
	r.storeImage(t, 4)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, u := range m.AvailableUpdates() {
					_ = u.Info.SoftwareVersion
				}
			}
		})
	}
	for i := range 50 {
		check(t, m, 0)
		m.versionReached(testPeer, uint32(i%5))
		m.productCheckFailedFor(0xFFF1, 0x8001, []prepared{{peer: testPeer}}, softwareupdate.ErrOTA)
	}
	close(stop)
	wg.Wait()
}

// TestAvailableUpdatesEmptyCheckRespectsScope (go-fabric#733): a check of
// the ledgers only that finds nothing leaves an update a check with the
// stored images found — the stored image it did not look at still offers
// it — and withdraws one a ledger-only check found; a check with the
// stored images withdraws either.
func TestAvailableUpdatesEmptyCheckRespectsScope(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, l := r.start(t)
	file := r.storeImage(t, 2)
	check(t, m, 0)
	if _, err := r.images.Delete(context.Background(), softwareupdate.DeleteOptions{Filename: file}); err != nil {
		t.Fatal(err)
	}
	checkScope(t, m, 0, false)
	if got := m.AvailableUpdates(); len(got) != 1 || got[0].LedgerOnly {
		t.Fatalf("AvailableUpdates = %+v after a ledger-only empty check, want the stored-found update kept", got)
	}
	if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
		t.Fatalf("%d withdrawn events after a ledger-only empty check, want none", n)
	}
	checkScope(t, m, 0, true)
	if got := m.AvailableUpdates(); len(got) != 0 {
		t.Fatalf("AvailableUpdates = %+v after a full empty check, want none", got)
	}
	l.await(t, softwareupdate.UpdateWithdrawn, 1)

	m.mu.Lock()
	m.foundLocked(testPeer, softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 3}, 0, false)
	m.unlock()
	if got := m.AvailableUpdates(); len(got) != 1 || !got[0].LedgerOnly {
		t.Fatalf("AvailableUpdates = %+v, want a ledger-only update", got)
	}
	checkScope(t, m, 0, false)
	if got := m.AvailableUpdates(); len(got) != 0 {
		t.Fatalf("AvailableUpdates = %+v after a ledger-only empty check, want the ledger-only update withdrawn", got)
	}
	l.await(t, softwareupdate.UpdateWithdrawn, 2)
}

// TestAvailableUpdatesNodeAtTheVersionDuringTheCheck (go-fabric#733): a
// node seen at the found version while the check runs gets no kept update,
// and a stale one is withdrawn; updateAvailable is still reported, as
// matter.js reports it: the check calls requestConsentForUpdate
// (SoftwareUpdateManager.ts:932 at db91886c, inside #mutate :926-934), which
// emits updateAvailable (SoftwareUpdateManager.ts:1257-1258). In
// the other order, the version reported after the check withdraws it.
func TestAvailableUpdatesNodeAtTheVersionDuringTheCheck(t *testing.T) {
	t.Parallel()
	t.Run("version first", func(t *testing.T) {
		t.Parallel()
		r := newAvailableRig()
		m, l := r.start(t)
		r.storeImage(t, 2)
		m.mu.Lock()
		m.foundLocked(testPeer, softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 1}, 0, true)
		m.observed[testPeer] = 2
		m.unlock()
		check(t, m, 0)
		if got := m.AvailableUpdates(); len(got) != 0 {
			t.Fatalf("AvailableUpdates = %+v for a node at the found version, want none", got)
		}
		if ev := l.await(t, softwareupdate.UpdateWithdrawn, 1)[0]; ev.Info.SoftwareVersion != 1 {
			t.Fatalf("withdrawn %+v, want the stale update to 1", ev)
		}
		l.await(t, softwareupdate.UpdateAvailable, 1)
		if stored, _ := r.available.snapshot(); len(stored) != 0 {
			t.Fatalf("stored %+v, want none", stored)
		}
	})
	t.Run("check first", func(t *testing.T) {
		t.Parallel()
		r := newAvailableRig()
		m, l := r.start(t)
		r.storeImage(t, 2)
		m.mu.Lock()
		m.observed[testPeer] = 0
		m.mu.Unlock()
		check(t, m, 0)
		if got := m.AvailableUpdates(); len(got) != 1 {
			t.Fatalf("AvailableUpdates = %+v, want the update to 2", got)
		}
		m.versionReached(testPeer, 2)
		if got := m.AvailableUpdates(); len(got) != 0 {
			t.Fatalf("AvailableUpdates = %+v once the node runs 2, want none", got)
		}
		l.await(t, softwareupdate.UpdateWithdrawn, 1)
	})
}

// TestAvailableUpdatesOtherProductUntouched (go-fabric#733): an empty or a
// failed check of one product leaves a kept update of another product
// alone.
func TestAvailableUpdatesOtherProductUntouched(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, l := r.start(t)
	other := softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8002, SoftwareVersion: 2}
	m.mu.Lock()
	m.foundLocked(testPeer, other, 0, true)
	m.unlock()
	targets := []prepared{{peer: testPeer}}
	m.productHasNoUpdate(0xFFF1, 0x8001, targets, true)
	m.productCheckFailedFor(0xFFF1, 0x8001, targets, softwareupdate.ErrOTA)
	got := m.AvailableUpdates()
	if len(got) != 1 || got[0].Info != other || !got[0].CheckFailedAt.IsZero() || got[0].CheckError != "" {
		t.Fatalf("AvailableUpdates = %+v, want the other product's update untouched", got)
	}
	if n := len(l.of(softwareupdate.UpdateWithdrawn)); n != 0 {
		t.Fatalf("%d withdrawn events, want none", n)
	}
}

// TestAvailableUpdatesSaveFailureRetriedByTheNextOperation (go-fabric#733):
// a failed Save leaves the updates unsaved, and the manager's next
// operation saves them, as the consents' store.
func TestAvailableUpdatesSaveFailureRetriedByTheNextOperation(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, _ := r.start(t)
	r.storeImage(t, 2)
	r.available.mu.Lock()
	r.available.failSaves = 1
	r.available.mu.Unlock()
	check(t, m, 0)
	if stored, saves := r.available.snapshot(); saves != 1 || len(stored) != 0 {
		t.Fatalf("%d saves, stored %+v; want one failed save", saves, stored)
	}
	m.NodeDeleted(otherPeer)
	if stored, saves := r.available.snapshot(); saves != 2 || len(stored) != 1 || stored[0].Info.SoftwareVersion != 2 {
		t.Fatalf("%d saves, stored %+v; want the update to 2 saved by the next operation", saves, stored)
	}
}

// TestAvailableUpdatesOlderSnapshotNeverOverwritesANewer (go-fabric#733):
// a save of an older snapshot that runs after a newer one's saves nothing.
func TestAvailableUpdatesOlderSnapshotNeverOverwritesANewer(t *testing.T) {
	t.Parallel()
	r := newAvailableRig()
	m, _ := r.start(t)
	_, base := r.available.snapshot()
	m.mu.Lock()
	m.foundLocked(testPeer, softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 2}, 0, true)
	older := m.takeAvailableSaveLocked()
	m.foundLocked(testPeer, softwareupdate.SoftwareUpdateInfo{VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: 3}, 0, true)
	newer := m.takeAvailableSaveLocked()
	m.mu.Unlock()
	newer()
	older()
	stored, n := r.available.snapshot()
	if n != base+1 || len(stored) != 1 || stored[0].Info.SoftwareVersion != 3 {
		t.Fatalf("%d saves, stored %+v; want one save of the update to 3", n-base, stored)
	}
}
