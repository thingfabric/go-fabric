// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// ended waits for the end of a transfer.
func ended(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	limit, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	select {
	case <-done:
	case <-limit.Done():
		t.Fatalf("%s was not cancelled", what)
	}
}

// TestOTAAdmissionStandaloneAndManagerAgree: a requestor with no queued update
// is answered the same by the manager without a queue and the controller's,
// query for query, across a transfer, its restart and an orphaned transfer.
func TestOTAAdmissionStandaloneAndManagerAgree(t *testing.T) {
	t.Parallel()
	script := func(t *testing.T, r *attemptRig) []provdef.StatusEnum {
		t.Helper()
		var got []provdef.StatusEnum
		query := func(session datatype.SessionID) provdef.QueryImageResponse {
			resp := r.query(t, session, 1)
			got = append(got, resp.Status)
			return resp
		}
		query(7)
		offer := query(7) // replaces the offer before it
		first := r.startTransfer(t, 7, *offer.ImageUri)
		query(7) // while its own transfer runs
		r.clock.Advance(time.Second)
		offer = query(8) // restarted
		ended(t, "the transfer of the restarted requestor", first)
		second := r.startTransfer(t, 8, *offer.ImageUri)
		r.clock.Advance(time.Second)
		r.notify(t, *offer.UpdateToken, 2) // leaves the transfer without an attempt
		query(9)
		ended(t, "the orphaned transfer", second)
		return got
	}
	want := []provdef.StatusEnum{
		provdef.StatusUpdateAvailable, provdef.StatusUpdateAvailable, provdef.StatusBusy, provdef.StatusUpdateAvailable, provdef.StatusUpdateAvailable,
	}
	t.Run("the controller's manager", func(t *testing.T) {
		t.Parallel()
		if got := script(t, newAttemptRig(t)); !slices.Equal(got, want) {
			t.Errorf("answers %v, want %v", got, want)
		}
	})
	t.Run("the standalone manager", func(t *testing.T) {
		t.Parallel()
		r := &attemptRig{managerRig: newManagerRig(t, nil), bdx: bdx.NewResponder(nil)}
		r.bdx.SetClock(r.clock)
		p, err := mattercore.NewOTAProvider(mattercore.OTAProviderConfig{
			Version:     versiontest.Profile(),
			ImageSource: attemptSource{img: bytes.Repeat([]byte{0x42}, 3000)}, BDX: r.bdx, Clock: r.clock,
			NodeID: func(datatype.FabricIndex) (datatype.NodeID, bool) { return 1, true },
		})
		if err != nil {
			t.Fatal(err)
		}
		r.p = p
		if got := script(t, r); !slices.Equal(got, want) {
			t.Errorf("answers %v, want %v", got, want)
		}
	})
}

// TestManagerCloseEndsAttemptsEntryKeepsFollowing: Close ends every attempt,
// and a queued update goes on following the one it followed.
func TestManagerCloseEndsAttemptsEntryKeepsFollowing(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	r.queue(2, statusPtr(mattercore.OTAUpdateDownloading))
	a := r.m.attempts.All()[0]
	r.m.Close()
	if !a.Ended() {
		t.Error("the attempt outlived Close")
	}
	wantPhases(t, r, phase{2, "progress", tokenHex(a)})
}

// TestManagerNodeDeletedEndsAttemptsWithoutReset: the attempts of a deleted node
// end and its queued update goes without having been reset for a retry; another
// node's attempt runs on.
func TestManagerNodeDeletedEndsAttemptsWithoutReset(t *testing.T) {
	t.Parallel()
	var events []softwareupdate.UpdateEventKind
	r := newManagerRig(t, nil)
	r.on = func(ev softwareupdate.UpdateEvent) { events = append(events, ev.Kind) }
	r.queue(2, statusPtr(mattercore.OTAUpdateDownloading))
	a := r.m.attempts.All()[0]
	other := providerPorts{r.m}.BeginQuery(context.Background(), mattercore.OTAPeer{FabricIndex: 1, NodeID: 0x99})
	r.setNode(true, nil)
	r.m.NodeDeleted(testPeer)
	if !a.Ended() || other.Ended() {
		t.Errorf("the deleted node's attempt ended: %t, another's: %t", a.Ended(), other.Ended())
	}
	wantPhases(t, r)
	if want := []softwareupdate.UpdateEventKind{softwareupdate.UpdateConsentChanged}; !slices.Equal(events, want) {
		t.Errorf("events %v, want %v", events, want)
	}
}

// TestManagerFailUpdateCancelsOnlyAnApplyingAttempt: a failed update ends its
// attempt, whose last status is Cancelled when it applied and stays otherwise.
func TestManagerFailUpdateCancelsOnlyAnApplyingAttempt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ before, after mattercore.OTAUpdateStatus }{
		"applying":    {mattercore.OTAUpdateApplying, mattercore.OTAUpdateCancelled},
		"downloading": {mattercore.OTAUpdateDownloading, mattercore.OTAUpdateDownloading},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, nil)
			r.interceptAnnouncements(hanging)
			r.queue(2, statusPtr(tc.before))
			a := r.m.attempts.All()[0]
			failUpdate(t, r.m)
			if a.Status() != tc.after || !a.Ended() {
				t.Errorf("the attempt is %v, ended %t, want %v and ended", a.Status(), a.Ended(), tc.after)
			}
			if failed, _ := r.counts(); failed != 1 {
				t.Errorf("%d updates reported failed", failed)
			}
		})
	}
}

// TestManagerConsentReplacedKeepsTheOldOffersApplyRight: a consent to another
// version takes no right from an offer already made; only its removal does.
func TestManagerConsentReplacedKeepsTheOldOffersApplyRight(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		remove uint32
		want   bool
	}{
		"replaced":            {0, true},
		"and the old removed": {2, false},
		"and the new removed": {3, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, nil)
			r.interceptAnnouncements(hanging)
			r.consentTo(t, 2)
			offer := deliverOffer(t, r, 2)
			r.consentTo(t, 3)
			if tc.remove != 0 {
				if err := r.m.RemoveConsent(testPeer, tc.remove); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.applyUpdate(offer.Token(), 2); got != tc.want {
				t.Errorf("the apply of the old offer is allowed: %t, want %t", got, tc.want)
			}
		})
	}
}

// TestManagerApplyUnderATokenOfAnEndedAttemptProceeds: once its attempt is over, a
// token is an unknown one: an apply of a version under it is allowed, and one of
// version 0 is not.
func TestManagerApplyUnderATokenOfAnEndedAttemptProceeds(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	r.interceptAnnouncements(hanging)
	r.consentTo(t, 2)
	offer := deliverOffer(t, r, 2)
	if err := r.m.RemoveConsent(testPeer, 0); err != nil {
		t.Fatal(err)
	}
	if r.applyUpdate(offer.Token(), 2) {
		t.Fatal("the offer kept its apply right")
	}
	r.m.mu.Lock()
	r.m.attempts.EndAttempt(offer)
	r.m.unlock()
	if r.applyUpdate(offer.Token(), 0) || !r.applyUpdate(offer.Token(), 2) {
		t.Error("want version 0 refused and version 2 allowed under the ended attempt's token")
	}
}

// orderedStore is both stores of a manager; it lists what was saved.
type orderedStore struct {
	mu    sync.Mutex
	saved []string
	// panics is the set whose next save panics, "" for none.
	panics string
}

func (s *orderedStore) add(set string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.panics == set {
		s.panics = ""
		panic(errStorePanicked)
	}
	s.saved = append(s.saved, set)
}

// errStorePanicked is what a save of [orderedStore] panics with.
var errStorePanicked = errors.New("the store panicked")

// recovered runs change as a caller does that survives a panic of the host's store,
// and reports whether there was one.
func recovered(change func()) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			if err, ok := r.(error); !ok || !errors.Is(err, errStorePanicked) {
				panic(r)
			}
			panicked = true
		}
	}()
	change()
	return false
}

// take returns what was saved since the last call.
func (s *orderedStore) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	saved := s.saved
	s.saved = nil
	return saved
}

type orderedConsents struct{ *orderedStore }

func (orderedConsents) Load(context.Context) ([]softwareupdate.StoredConsent, error) { return nil, nil }

func (s orderedConsents) Save(context.Context, []softwareupdate.StoredConsent) error {
	s.add("consents")
	return nil
}

type orderedAvailable struct{ *orderedStore }

func (orderedAvailable) Load(context.Context) ([]softwareupdate.AvailableUpdate, error) {
	return nil, nil
}

func (s orderedAvailable) Save(context.Context, []softwareupdate.AvailableUpdate) error {
	s.add("available")
	return nil
}

// orderedManager starts a manager over st with a consent of testPeer and an update
// found for it. The announcement the consent started has ended.
func orderedManager(t *testing.T, st *orderedStore) *Manager {
	t.Helper()
	r := newPersistRig()
	m, err := New(Config{
		Registry: &client.Registry{}, Images: softwareupdate.NewImages(softwareupdate.ImagesConfig{}), Clock: r.clock,
		Consents: orderedConsents{st}, AvailableUpdates: orderedAvailable{st}, UpdateCheck: softwareupdate.CheckOnRequestOnly(), Logger: quietLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.seams().node = r.nodeOf
	m.seams().announce = func(context.Context, exchange.PeerAddress, datatype.EndpointNumber) error { return nil }
	m.Start()
	addConsent(t, m, 2)
	m.work.Wait()
	m.mu.Lock()
	m.known[testPeer] = softwareupdate.AvailableUpdate{Peer: testPeer}
	m.mu.Unlock()
	st.take()
	return m
}

// TestManagerSavesConsentsBeforeKnownUpdates: a change of both saves the
// consents first, before the call that made it returns.
func TestManagerSavesConsentsBeforeKnownUpdates(t *testing.T) {
	t.Parallel()
	st := &orderedStore{}
	m := orderedManager(t, st)
	m.NodeDeleted(testPeer)
	if got, want := st.take(), []string{"consents", "available"}; !slices.Equal(got, want) {
		t.Errorf("saved %v, want %v", got, want)
	}
}

// takeSaves takes the snapshots of what changed as the end of another operation of
// the manager does, and returns their saves.
func takeSaves(m *Manager) (consents, known func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.consentsKept.takeSaveLocked(), m.knownKept.takeSaveLocked()
}

// TestManagerChangeSavedByAnotherOperation: a change ends with a queue run that reads
// the registry off the manager's lock; another operation that ends meanwhile takes
// the change's snapshots. The call that made the change returns only once the other
// has saved them.
func TestManagerChangeSavedByAnotherOperation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := &orderedStore{}
		m := orderedManager(t, st)
		var consents, known func()
		present := m.seams().nodesPresent()
		m.seams().presenceOf = func() func(exchange.PeerAddress) bool {
			if consents == nil {
				consents, known = takeSaves(m)
			}
			return present
		}
		var returned atomic.Bool
		go func() {
			m.NodeDeleted(testPeer)
			returned.Store(true)
		}()
		synctest.Wait()
		if consents == nil || known == nil {
			t.Fatal("the change marked nothing to save before the registry was read")
		}
		for _, save := range []func(){consents, known} {
			if returned.Load() {
				t.Errorf("NodeDeleted returned with only %v saved", st.saved)
			}
			save()
			synctest.Wait()
		}
		if !returned.Load() {
			t.Error("NodeDeleted did not return after the saves")
		}
		if got, want := st.take(), []string{"consents", "available"}; !slices.Equal(got, want) {
			t.Errorf("saved %v, want %v", got, want)
		}
	})
}

// TestManagerSavePanics: a store that panics while an operation saves the snapshots it
// took of both sets leaves neither untried. An operation whose change they carry
// returns, and so does Close.
func TestManagerSavePanics(t *testing.T) {
	t.Parallel()
	for set, want := range map[string][]string{"consents": {"available"}, "available": {"consents"}} {
		t.Run(set, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := &orderedStore{}
				m := orderedManager(t, st)
				present := m.seams().nodesPresent()
				panicked := false
				m.seams().presenceOf = func() func(exchange.PeerAddress) bool {
					if !panicked {
						// Another operation ends here, with the snapshots of both sets.
						st.mu.Lock()
						st.panics = set
						st.mu.Unlock()
						panicked = recovered(func() { m.mu.Lock(); m.unlock() })
					}
					return present
				}
				var returned, closed atomic.Bool
				go func() {
					m.NodeDeleted(testPeer)
					returned.Store(true)
				}()
				synctest.Wait()
				if !panicked {
					t.Fatal("the other operation did not save the set")
				}
				if !returned.Load() {
					t.Error("NodeDeleted did not return")
				}
				if got := st.take(); !slices.Equal(got, want) {
					t.Errorf("saved %v, want %v", got, want)
				}
				go func() {
					m.Close()
					closed.Store(true)
				}()
				synctest.Wait()
				if !closed.Load() {
					t.Error("Close did not return")
				}
			})
		})
	}
}

// TestManagerLastSavePanics: when the store panics in the last save of the consents,
// which Close makes for a change that came as it began, the updates found still get
// theirs.
func TestManagerLastSavePanics(t *testing.T) {
	t.Parallel()
	st := &orderedStore{}
	m := orderedManager(t, st)
	m.goWork(func() {
		<-m.life.Done() // Close has begun and saves nothing more on the way
		m.mu.Lock()
		defer m.mu.Unlock()
		m.consentsKept.dirty, m.knownKept.dirty = true, true
		st.mu.Lock()
		defer st.mu.Unlock()
		st.panics = "consents"
	})
	if !recovered(m.Close) {
		t.Error("the panic did not reach the caller of Close")
	}
	if got, want := st.take(), []string{"available"}; !slices.Equal(got, want) {
		t.Errorf("saved %v, want %v", got, want)
	}
}

// TestManagerKnownUpdatesWaitForAnotherOperationsConsents: an operation that changes
// the updates found saves them only after the consents another operation is about to
// save: its set holds that operation's change too.
func TestManagerKnownUpdatesWaitForAnotherOperationsConsents(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := &orderedStore{}
		m := orderedManager(t, st)
		m.mu.Lock()
		m.forgetPeerLocked(testPeer)
		m.mu.Unlock()
		consents, known := takeSaves(m)
		go func() {
			m.mu.Lock()
			m.knownKept.dirty = true
			m.unlock()
		}()
		synctest.Wait()
		if got := st.take(); len(got) != 0 {
			t.Errorf("saved %v before the consents", got)
		}
		consents()
		synctest.Wait()
		known() // older than what the operation saved
		if got, want := st.take(), []string{"consents", "available"}; !slices.Equal(got, want) {
			t.Errorf("saved %v, want %v", got, want)
		}
	})
}

// TestManagerDropFabricForgetsItsPeers: with a removed fabric go the consents, the
// updates found and the queued updates of its nodes, silently but for the consent,
// though the registry still lists them: a later fabric on the index inherits none.
// Another fabric's stay.
func TestManagerDropFabricForgetsItsPeers(t *testing.T) {
	t.Parallel()
	other := exchange.PeerAddress{FabricIndex: 2, NodeID: 0x11}
	r := newManagerRig(t, nil)
	r.extra = map[exchange.PeerAddress]bool{other: true}
	r.interceptAnnouncements(hanging)
	for _, p := range []exchange.PeerAddress{testPeer, other} {
		if _, err := r.m.AddUpdateConsent(t.Context(), p, testTarget(2)); err != nil {
			t.Fatal(err)
		}
		r.m.mu.Lock()
		r.m.known[p] = softwareupdate.AvailableUpdate{Peer: p}
		r.m.startUpSuppress[p] = 7
		r.m.mu.Unlock()
	}
	if got := (providerPorts{r.m}).MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
		t.Errorf("holds the fabrics %v, want 1 and 2 for what a drop would take", got)
	}
	var events []softwareupdate.UpdateEvent
	r.mu.Lock()
	r.on = func(ev softwareupdate.UpdateEvent) { events = append(events, ev) }
	r.mu.Unlock()
	if err := (providerPorts{r.m}).MatterDropFabric(t.Context(), testPeer.FabricIndex); err != nil {
		t.Fatal(err)
	}
	if got := (providerPorts{r.m}).MatterHeldFabrics(); !slices.Equal(got, []datatype.FabricIndex{2}) {
		t.Errorf("holds the fabrics %v after the drop, want 2", got)
	}
	if r.m.HasConsent(testPeer, 0) || !r.m.HasConsent(other, 2) {
		t.Errorf("consent of the removed fabric's node: %t, of the other's: %t", r.m.HasConsent(testPeer, 0), r.m.HasConsent(other, 2))
	}
	if got := r.m.AvailableUpdates(); len(got) != 1 || got[0].Peer != other {
		t.Errorf("available %+v, want the other fabric's", got)
	}
	if got := r.m.QueuedUpdates(); len(got) != 1 || got[0].Peer != other {
		t.Errorf("queued %+v, want the other fabric's", got)
	}
	r.m.mu.Lock()
	suppressed := len(r.m.startUpSuppress)
	r.m.mu.Unlock()
	if suppressed != 1 {
		t.Errorf("%d startUps suppressed, want the other fabric's", suppressed)
	}
	if len(events) != 1 || events[0].Kind != softwareupdate.UpdateConsentChanged || events[0].Consented || events[0].Peer != testPeer {
		t.Errorf("events %+v, want the consent gone", events)
	}
}
