// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// loadCountingStore counts the loads of every row's payload.
type loadCountingStore struct {
	*memstore.Store
	loads atomic.Int32
}

func (s *loadCountingStore) LoadServerSubscriptions(ctx context.Context) ([][]byte, error) {
	s.loads.Add(1)
	return s.Store.LoadServerSubscriptions(ctx)
}

// TestSaveBoundsTheFabricWithoutLoadingRows: once a run began on its
// store, a save keeps its fabric's rows at the quota from the keys of the
// rows the bridge itself saved — no row's payload is loaded or decoded per
// save — and the rows kept are those the load-based bound keeps; the
// re-establishment's order check needs no load either while the order
// holds.
func TestSaveBoundsTheFabricWithoutLoadingRows(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 3}, nil)
		b.AttachSubscriptionManager(m)
		st := &loadCountingStore{Store: memstore.New()}
		b.AttachSubscriptionStore(st)
		b.beginSubscriptionRun(context.Background())
		st.loads.Store(0)

		save := func() uint32 {
			id := liveSubscription(t, b, m, 0xA1, true)
			b.persistSubscription(context.Background())
			return id
		}
		old := []uint32{save(), save(), save()}
		// End them without terminating them: their rows stay, as a session
		// loss leaves them.
		for _, id := range old {
			if err := m.Release(id); err != nil {
				t.Fatal(err)
			}
		}
		b.restoreCreationOrder(context.Background(), nil)
		n1, n2 := save(), save()
		if n := st.loads.Load(); n != 0 {
			t.Errorf("five saves and the order check loaded every row %d times, want 0", n)
		}
		if got, want := persistedIDs(t, st.Store), []uint32{old[2], n1, n2}; !slices.Equal(got, want) {
			t.Fatalf("rows after the cap = %#x, want %#x", got, want)
		}
	})
}

// failingSaveStore refuses saves while fail is set.
type failingSaveStore struct {
	loadCountingStore
	fail atomic.Bool
}

func (s *failingSaveStore) SaveServerSubscription(ctx context.Context, id uint32, fabric datatype.FabricIndex, peer datatype.NodeID, payload []byte) error {
	if s.fail.Load() {
		return errors.New("disk full")
	}
	return s.Store.SaveServerSubscription(ctx, id, fabric, peer, payload)
}

// TestFailedStoreWriteFallsBackToLoading: after a store write fails the
// bridge's keys may not say what the store holds, so the next bound loads
// the rows again.
func TestFailedStoreWriteFallsBackToLoading(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 3}, nil)
		b.AttachSubscriptionManager(m)
		st := &failingSaveStore{loadCountingStore: loadCountingStore{Store: memstore.New()}}
		b.AttachSubscriptionStore(st)
		b.beginSubscriptionRun(context.Background())
		st.fail.Store(true)
		liveSubscription(t, b, m, 0xA1, true)
		b.persistSubscription(context.Background())
		st.fail.Store(false)
		st.loads.Store(0)
		liveSubscription(t, b, m, 0xA1, true)
		b.persistSubscription(context.Background())
		if st.loads.Load() == 0 {
			t.Error("the save after a failed one bounded the fabric from keys that may be wrong")
		}
	})
}

// slowSaveStore holds the first save until release closes and records the
// order of the saves.
type slowSaveStore struct {
	*memstore.Store
	release chan struct{}
	first   sync.Once
	mu      sync.Mutex
	saved   []uint32
}

func (s *slowSaveStore) SaveServerSubscription(ctx context.Context, id uint32, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, payload []byte) error {
	s.first.Do(func() { <-s.release })
	s.mu.Lock()
	s.saved = append(s.saved, id)
	s.mu.Unlock()
	return s.Store.SaveServerSubscription(ctx, id, fabricIndex, peerNodeID, payload)
}

// TestSlowStoreHoldsNoSubscribeUp: while the store takes its time over one
// subscription, another Subscribe begins and ends without waiting for it; the
// store still sees the subscriptions in the order they were activated, and
// the one whose turn had not come and was terminated is not recorded.
func TestSlowStoreHoldsNoSubscribeUp(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		m := subscription.NewManager(subscription.Config{Version: versiontest.Profile(), MaxSubscriptionsPerFabric: 8}, nil)
		b.AttachSubscriptionManager(m)
		st := &slowSaveStore{Store: memstore.New(), release: make(chan struct{})}
		b.AttachSubscriptionStore(st)
		b.beginSubscriptionRun(context.Background())

		first := liveSubscription(t, b, m, 0xA1, true)
		var others sync.WaitGroup
		others.Go(func() { b.persistSubscription(context.Background()) })
		synctest.Wait()

		b.noteSubscriptionEstablishmentStarted(1, 0xB2)
		second, gone, third := liveSubscription(t, b, m, 0xB2, true), liveSubscription(t, b, m, 0xB2, true), liveSubscription(t, b, m, 0xC3, true)
		b.persistSubscription(context.Background())
		if err := m.Release(gone); err != nil {
			t.Fatal(err)
		}
		close(st.release)
		others.Wait()
		if want := []uint32{first, second, third}; !slices.Equal(st.saved, want) || !slices.Equal(persistedIDs(t, st.Store), want) {
			t.Errorf("saved %#x, rows %#x; want %#x", st.saved, persistedIDs(t, st.Store), want)
		}
	})
}
