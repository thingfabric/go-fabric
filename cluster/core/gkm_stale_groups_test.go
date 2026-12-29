// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// reloadFailStore fails the group state's read of a fabric's key sets
// while fail is set: a Reload that cannot refresh.
type reloadFailStore struct {
	*fakeStore
	fail atomic.Bool
}

func (s *reloadFailStore) ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	if s.fail.Load() {
		return nil, errors.New("injected reload failure")
	}
	return s.fakeStore.ListGroupKeySets(ctx, fabricIndex)
}

// A change the store took answers success when the reload of the
// operational group state fails; the state is marked stale and reloaded by
// the server's next command.
func TestGKMStoredChangeSucceedsAndTheStaleGroupStateIsReloaded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	if _, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: 0xA}); err != nil {
		t.Fatal(err)
	}
	mgrStore := &reloadFailStore{fakeStore: fs}
	mgr, err := groups.NewManager(mgrStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatalf("KeySetWrite: %v", err)
	}
	mgrStore.fail.Store(true)
	if _, err := gkm.MatterWrite(fabricCtx(1), 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 7}}); err != nil {
		t.Fatalf("GroupKeyMap write the store took, its reload failing: %v, want success", err)
	}
	if list, _ := fs.ListGroupKeyMappings(ctx, 1); len(list) != 1 {
		t.Fatalf("stored mappings = %d, want 1", len(list))
	}
	if ok, _ := mgr.HasKeyMapping(ctx, 1, 5); ok {
		t.Fatal("the group state took the mapping although its reload failed")
	}
	mgrStore.fail.Store(false)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x04, nil); err != nil {
		t.Fatalf("KeySetReadAllIndices: %v", err)
	}
	if ok, err := mgr.HasKeyMapping(ctx, 1, 5); !ok || err != nil {
		t.Errorf("group state after the next command: mapping held %v (%v), want the stored mapping reloaded", ok, err)
	}
}

// KeySetWrite refuses a null EpochKey1 / EpochKey2 whose start time is
// not null — a start time of 0 included — with InvalidCommand, as matter.js
// does; the generated request carries the null.
func TestGKMKeySetWriteNullKeyWithAStartTimeIsInvalidCommand(t *testing.T) {
	t.Parallel()
	base := func() gkmdef.KeySetWriteRequest {
		return gkmdef.KeySetWriteRequest{GroupKeySet: gkmdef.GroupKeySetStruct{
			GroupKeySetId:          7,
			GroupKeySecurityPolicy: gkmdef.GroupKeySecurityPolicyTrustFirst,
			EpochKey0:              spec.Nullable[[]byte]{Value: make([]byte, 16)},
			EpochStartTime0:        spec.Nullable[uint64]{Value: 1000},
			EpochKey1:              spec.Nullable[[]byte]{Null: true},
			EpochStartTime1:        spec.Nullable[uint64]{Null: true},
			EpochKey2:              spec.Nullable[[]byte]{Null: true},
			EpochStartTime2:        spec.Nullable[uint64]{Null: true},
		}}
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, base()); err != nil {
		t.Fatalf("KeySetWrite with both later epochs null: %v", err)
	}
	slot1 := base()
	slot1.GroupKeySet.EpochStartTime1 = spec.Nullable[uint64]{Value: 0}
	slot2 := base()
	slot2.GroupKeySet.EpochStartTime2 = spec.Nullable[uint64]{Value: 0}
	for name, req := range map[string]gkmdef.KeySetWriteRequest{"EpochKey1 null, EpochStartTime1 0": slot1, "EpochKey2 null, EpochStartTime2 0": slot2} {
		if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, req); specserver.StatusOf(err) != contract.StatusInvalidCommand {
			t.Errorf("%s: %v, want InvalidCommand", name, err)
		}
	}
}

// gatedListStore reads the first ListGroupKeySets and then holds its
// answer until a second one enters or the other writer has had gateYields
// turns of the scheduler: a window counted in scheduling turns, not on the
// wall clock. The answer is read before the hold, so a second writer that
// is not kept out stores its key set while the first holds a list without
// it.
type gatedListStore struct {
	*fakeStore
	calls   atomic.Int32
	entered chan struct{}
}

// gateYields bounds gatedListStore's hold.
const gateYields = 10_000

func (s *gatedListStore) ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	switch s.calls.Add(1) {
	case 1:
		sets, err := s.fakeStore.ListGroupKeySets(ctx, fabricIndex)
		for range gateYields {
			select {
			case <-s.entered:
				return sets, err
			default:
				runtime.Gosched()
			}
		}
		return sets, err
	case 2:
		close(s.entered)
	}
	return s.fakeStore.ListGroupKeySets(ctx, fabricIndex)
}

// Two KeySetWrites of new ids one below the cap: the budget check and the
// store are one step, so only one is taken.
func TestGKMConcurrentKeySetWritesKeepTheBudget(t *testing.T) {
	t.Parallel()
	st := &gatedListStore{fakeStore: newFakeStore(), entered: make(chan struct{})}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st, MaxGroupKeysPerFabric: 2})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var ok, exhausted atomic.Int32
	for _, id := range []uint16{7, 8} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(id))
			switch specserver.StatusOf(err) {
			case contract.StatusSuccess:
				ok.Add(1)
			case contract.StatusResourceExhausted:
				exhausted.Add(1)
			default:
				t.Errorf("KeySetWrite %d = %v, want SUCCESS or RESOURCE_EXHAUSTED", id, err)
			}
		}()
	}
	wg.Wait()
	if n, m := ok.Load(), exhausted.Load(); n != 1 || m != 1 {
		t.Errorf("%d new key sets taken and %d refused RESOURCE_EXHAUSTED at one below the cap, want 1 and 1", n, m)
	}
}

// A GroupKeyMap write that only reorders the held bindings is a change: it
// is stored and advances the DataVersion; the held list written again in
// its order is not. Over memstore and over the in-memory fake, which keeps
// the written order.
func TestGKMGroupKeyMapReorderIsAChange(t *testing.T) {
	t.Parallel()
	for name, st := range map[string]core.GroupStoreFacade{"memstore": memstore.New(), "fake": newFakeStore()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if _, err := st.(interface {
				AddFabric(context.Context, mstore.FabricRecord, ...datatype.FabricIndex) (datatype.FabricIndex, error)
			}).AddFabric(ctx, mstore.FabricRecord{FabricID: 0xA, RootPublicKey: []byte{4, 1}}); err != nil {
				t.Fatal(err)
			}
			gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
				t.Fatal(err)
			}
			held, err := st.ListGroupKeyMappings(ctx, 1)
			if err != nil || len(held) != 0 {
				t.Fatalf("held mappings = %v, %v", held, err)
			}
			first := []gkmdef.GroupKeyMapStruct{{GroupId: 3, GroupKeySetId: 7}, {GroupId: 5, GroupKeySetId: 7}}
			if changedIDs, err := gkm.MatterWrite(fabricCtx(1), 0x0000, first); err != nil || len(changedIDs) == 0 {
				t.Fatalf("first write: changed %v, %v", (len(changedIDs) > 0), err)
			}
			v := gkm.MatterDataVersion()
			if changedIDs, err := gkm.MatterWrite(fabricCtx(1), 0x0000, first); err != nil || (len(changedIDs) > 0) {
				t.Errorf("the held list again, in its order: changed %v, %v; want unchanged", (len(changedIDs) > 0), err)
			}
			reordered := []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 7}, {GroupId: 3, GroupKeySetId: 7}}
			if changedIDs, err := gkm.MatterWrite(fabricCtx(1), 0x0000, reordered); err != nil || len(changedIDs) == 0 {
				t.Errorf("a reorder-only write: changed %v, %v; want stored", (len(changedIDs) > 0), err)
			}
			if gkm.MatterDataVersion() == v {
				t.Error("a reorder-only write left the DataVersion")
			}
		})
	}
}

// A KeySetRemove the store took, whose reload of the group state fails,
// answers success and fails closed: the removed key set no longer
// authenticates group messages before any reload succeeded; the reload
// that succeeds re-announces the memberships; a stale fabric that is
// removed is unmarked.
func TestGKMFailedReloadAfterARemovalFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	if _, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: 0xA}); err != nil {
		t.Fatal(err)
	}
	mgrStore := &reloadFailStore{fakeStore: fs}
	mgr, err := groups.NewManager(mgrStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	var announced atomic.Int32
	mgr.OnMembershipChanged(func() { announced.Add(1) })
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterWrite(fabricCtx(1), 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 7}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := mgr.HasUsableKey(ctx, 1, 5); !ok || err != nil {
		t.Fatalf("group 5 before the removal: usable key %v, %v", ok, err)
	}
	mgrStore.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x03, gkmdef.KeySetRemoveRequest{GroupKeySetId: 7}); err != nil {
		t.Fatalf("KeySetRemove the store took: %v, want success", err)
	}
	if ok, _ := mgr.HasUsableKey(ctx, 1, 5); ok {
		t.Fatal("the removed key set still serves group 5 while the group state could not reload")
	}
	mgrStore.fail.Store(false)
	before := announced.Load()
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x04, nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := mgr.HasUsableKey(ctx, 1, 5); ok {
		t.Error("group 5 has a usable key after the reload; key set 7 was removed")
	}
	if len(gkm.StaleGroupFabrics()) != 0 {
		t.Errorf("stale fabrics after the reload succeeded: %v", gkm.StaleGroupFabrics())
	}
	if announced.Load() == before {
		t.Error("the recovered reload did not re-announce the memberships")
	}
	// A stale fabric whose row goes is unmarked at the next command.
	mgrStore.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(8)); err != nil {
		t.Fatal(err)
	}
	mgrStore.fail.Store(false)
	if err := fs.RemoveFabric(ctx, 1); err != nil {
		t.Fatal(err)
	}
	_, _ = gkm.MatterInvoke(fabricCtx(2), 0x04, nil)
	if got := gkm.StaleGroupFabrics(); len(got) != 0 {
		t.Errorf("stale fabrics after the fabric's removal: %v, want none", got)
	}
}

// countingReloadStore fails the group state's key-set read while fail is
// set and counts the failed reads.
type countingReloadStore struct {
	*fakeStore
	fail   atomic.Bool
	failed atomic.Int32
}

func (s *countingReloadStore) ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	if s.fail.Load() {
		s.failed.Add(1)
		return nil, errors.New("injected reload failure")
	}
	return s.fakeStore.ListGroupKeySets(ctx, fabricIndex)
}

// A stale group state is reloaded on the clock, not only by the next
// GroupKeyManagement command: after 1 s, then with the wait doubled per
// failed retry; the reload that succeeds unmarks the fabric and the group
// state serves the stored keys; MatterClose disarms the retry.
func TestGKMStaleGroupStateIsRetriedOnTheClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	fs := newFakeStore()
	if _, err := fs.AddFabric(ctx, mstore.FabricRecord{FabricID: 0xA}); err != nil {
		t.Fatal(err)
	}
	mgrStore := &countingReloadStore{fakeStore: fs}
	mgr, err := groups.NewManager(mgrStore, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterWrite(fabricCtx(1), 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 5, GroupKeySetId: 7}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddEndpointForGroup(ctx, 1, 5, 1, new("")); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Load(ctx); err != nil {
		t.Fatal(err)
	}
	mgrStore.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatalf("KeySetWrite the store took: %v", err)
	}
	attempts := mgrStore.failed.Load()
	clk.Advance(time.Second)
	if got := mgrStore.failed.Load(); got <= attempts {
		t.Fatal("no retry after 1 s")
	}
	attempts = mgrStore.failed.Load()
	clk.Advance(time.Second)
	if got := mgrStore.failed.Load(); got != attempts {
		t.Errorf("a retry 1 s after the first; want the wait doubled to 2 s")
	}
	mgrStore.fail.Store(false)
	clk.Advance(time.Second)
	if got := gkm.StaleGroupFabrics(); len(got) != 0 {
		t.Fatalf("stale fabrics after the retry that could read: %v", got)
	}
	if ok, err := mgr.HasUsableKey(ctx, 1, 5); !ok || err != nil {
		t.Errorf("group 5 after the retry: usable key %v, %v; want the stored key set 7", ok, err)
	}
	// The memberships the forget withdrew are back once the retry
	// succeeded (the re-announcement's Load, which loads a fabric
	// ForgetFabric dropped again while the store still holds it).
	ms, err := mgr.Memberships(ctx)
	if err != nil || !slices.ContainsFunc(ms, func(m groups.Membership) bool { return m.FabricIndex == 1 && m.GroupID == 5 }) {
		t.Errorf("memberships after the retry = %+v, %v; want fabric 1's group 5", ms, err)
	}
	// Quiesced: no retry runs.
	mgrStore.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(8)); err != nil {
		t.Fatal(err)
	}
	_ = gkm.MatterClose(context.Background())
	attempts = mgrStore.failed.Load()
	clk.Advance(time.Hour)
	if got := mgrStore.failed.Load(); got != attempts {
		t.Errorf("%d reloads after MatterClose, want none", got-attempts)
	}
}

// gatedReloadStore fails the group state's key-set read while fail is set;
// while gate is set the read first says it entered and waits for release.
type gatedReloadStore struct {
	*fakeStore
	fail     atomic.Bool
	gate     atomic.Bool
	failed   atomic.Int32
	entered  chan struct{}
	release  chan struct{}
	failList atomic.Bool
	onList   func() // set before use: counts the re-announcement's listing
}

func (s *gatedReloadStore) ListGroupKeySets(ctx context.Context, fabricIndex datatype.FabricIndex) ([]mstore.GroupKeySet, error) {
	if s.gate.CompareAndSwap(true, false) {
		s.entered <- struct{}{}
		<-s.release
	}
	if s.fail.Load() {
		s.failed.Add(1)
		return nil, errors.New("injected reload failure")
	}
	return s.fakeStore.ListGroupKeySets(ctx, fabricIndex)
}

func (s *gatedReloadStore) ListFabrics(ctx context.Context) ([]mstore.FabricRecord, error) {
	if s.onList != nil {
		s.onList()
	}
	if s.failList.Load() {
		return nil, errors.New("injected fabric listing failure")
	}
	return s.fakeStore.ListFabrics(ctx)
}

func newGatedGKM(t *testing.T, clk *clocktest.Fake) (*core.GroupKeyManagement, *gatedReloadStore, *groups.Manager) {
	t.Helper()
	fs := newFakeStore()
	if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 0xA}); err != nil {
		t.Fatal(err)
	}
	st := &gatedReloadStore{fakeStore: fs, entered: make(chan struct{}), release: make(chan struct{})}
	mgr, err := groups.NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, Groups: mgr, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	return gkm, st, mgr
}

// MatterClose while a retry's reload runs: the failing reload arms no
// next retry.
func TestGKMRetryRunningAtQuiesceArmsNoNext(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	gkm, st, _ := newGatedGKM(t, clk)
	st.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatal(err)
	}
	st.gate.Store(true)
	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		clk.Advance(time.Second)
	}()
	<-st.entered
	_ = gkm.MatterClose(context.Background())
	close(st.release)
	<-advanced
	before := st.failed.Load()
	clk.Advance(time.Hour)
	if got := st.failed.Load(); got != before {
		t.Errorf("%d reloads after MatterClose, want none: the running retry armed another", got-before)
	}
	if len(gkm.StaleGroupFabrics()) != 1 {
		t.Errorf("stale fabrics = %v, want fabric 1 still marked", gkm.StaleGroupFabrics())
	}
}

// A reload that succeeds whose re-announcement of the memberships fails
// keeps the fabric marked and the retry owed; the retry that announces
// unmarks it.
func TestGKMFailedReannounceKeepsTheFabricStale(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	gkm, st, _ := newGatedGKM(t, clk)
	st.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatal(err)
	}
	st.fail.Store(false)
	st.failList.Store(true) // Load's listing of the fabrics fails
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x04, nil); err != nil {
		t.Fatal(err)
	}
	if got := gkm.StaleGroupFabrics(); len(got) != 1 {
		t.Fatalf("stale fabrics after a failed re-announcement = %v, want fabric 1", got)
	}
	st.failList.Store(false)
	clk.Advance(staleRetryWindow)
	if got := gkm.StaleGroupFabrics(); len(got) != 0 {
		t.Errorf("stale fabrics after the retry = %v, want none", got)
	}
}

// staleRetryWindow covers the first retries' waits (1 s, 2 s).
const staleRetryWindow = 3 * time.Second

// A sole stale fabric whose reload succeeds and whose re-announcement keeps
// failing is retried with the backoff going on — after 1 s, 2 s, 4 s —
// not every second.
func TestGKMFailedReannounceKeepsTheBackoff(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	gkm, st, _ := newGatedGKM(t, clk)
	var loads atomic.Int32
	st.onList = func() { loads.Add(1) }
	st.fail.Store(true)
	if _, err := gkm.MatterInvoke(fabricCtx(1), 0x00, validKeySet(7)); err != nil {
		t.Fatal(err)
	}
	st.fail.Store(false)
	st.failList.Store(true) // every re-announcement fails
	for i, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		before := loads.Load()
		clk.Advance(wait - time.Millisecond)
		if got := loads.Load(); got != before {
			t.Fatalf("retry %d ran before its wait of %v", i+1, wait)
		}
		clk.Advance(time.Millisecond)
		if got := loads.Load(); got == before {
			t.Fatalf("retry %d did not run after %v", i+1, wait)
		}
	}
	if got := gkm.StaleGroupFabrics(); len(got) != 1 {
		t.Errorf("stale fabrics = %v, want fabric 1 still marked", got)
	}
}
