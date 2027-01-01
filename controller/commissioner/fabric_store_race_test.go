// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"runtime"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
)

// othersRun hands the processor over often enough that every goroutine that
// can go on has gone on: a caller that waits for a lock is waiting then.
func othersRun(until func() bool) {
	for range 200 {
		if until() {
			return
		}
		runtime.Gosched()
	}
}

// meetingFabricStore holds every load back until another one has read the
// store too, or until nothing else moves: two callers that load without
// excluding each other both see what was stored before either saved.
type meetingFabricStore struct {
	ca.MemoryStore
	mu   sync.Mutex
	next chan struct{} // closed by the load the one before waits for
}

func (s *meetingFabricStore) LoadFabric(ctx context.Context) (ca.FabricRecord, bool, error) {
	rec, ok, err := s.MemoryStore.LoadFabric(ctx)
	s.mu.Lock()
	if s.next != nil {
		close(s.next)
		s.next = nil
		s.mu.Unlock()
		return rec, ok, err
	}
	met := make(chan struct{})
	s.next = met
	s.mu.Unlock()
	othersRun(func() bool {
		select {
		case <-met:
			return true
		default:
			return false
		}
	})
	s.mu.Lock()
	if s.next == met {
		s.next = nil
	}
	s.mu.Unlock()
	return rec, ok, err
}

// storedNOC is the NOC st holds.
func storedNOC(t *testing.T, st ca.FabricStore) []byte {
	t.Helper()
	rec, ok, err := st.LoadFabric(context.Background())
	if err != nil || !ok {
		t.Fatalf("no stored fabric (%v)", err)
	}
	return rec.NOC
}

// twice runs fn on two goroutines at once.
func twice(fn func(i int)) {
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() { fn(i) })
	}
	wg.Wait()
}

// TestCreateFabricAtOnceMakesOne: of two CreateFabric calls on one empty
// store one makes the fabric and the other finds it; what the store holds is
// the fabric that was returned.
func TestCreateFabricAtOnceMakesOne(t *testing.T) {
	t.Parallel()
	st := &meetingFabricStore{}
	a := NewFabricAuthority(faCA(t), nil)
	var fabrics [2]*Fabric
	var errs [2]error
	twice(func(i int) {
		fabrics[i], errs[i] = a.CreateFabric(context.Background(), FabricConfig{FabricID: 1, RootNodeID: 1, Store: st})
	})
	made := 0
	for i, f := range fabrics {
		switch {
		case errs[i] == nil:
			made++
			if !bytes.Equal(f.Identity.NOC, storedNOC(t, &st.MemoryStore)) {
				t.Error("a fabric was returned that the store does not hold")
			}
		case !errors.Is(errs[i], errFabricExists):
			t.Errorf("CreateFabric: %v", errs[i])
		}
	}
	if made != 1 {
		t.Errorf("%d fabrics made on one store, want 1", made)
	}
}

// TestDefaultFabricAtOnceAgree: two DefaultFabric calls at once return the
// fabric the store holds, whether they create it or rotate its key.
func TestDefaultFabricAtOnceAgree(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]bool{"an empty store": false, "a stored fabric": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, authority := &meetingFabricStore{}, faCA(t)
			cfg := FabricConfig{FabricID: 1, RootNodeID: 1, Store: st}
			if stored {
				if _, err := NewFabric(context.Background(), authority, cfg); err != nil {
					t.Fatal(err)
				}
			}
			a := NewFabricAuthority(authority, nil)
			var fabrics [2]*Fabric
			twice(func(i int) {
				var err error
				if fabrics[i], err = a.DefaultFabric(context.Background(), cfg, stored); err != nil {
					t.Error(err)
				}
			})
			if t.Failed() {
				return
			}
			for i, f := range fabrics {
				if !bytes.Equal(f.Identity.NOC, storedNOC(t, &st.MemoryStore)) {
					t.Errorf("call %d returned a fabric with another NOC than the store's", i)
				}
			}
		})
	}
}

// TestSetLabelKeepsTheRotatedKey: a label set on a fabric whose key was
// rotated since it was loaded changes the stored label, never the stored key.
func TestSetLabelKeepsTheRotatedKey(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*FabricAuthority, *ca.MemoryStore, FabricConfig, *Fabric) {
		t.Helper()
		st := &ca.MemoryStore{}
		cfg := FabricConfig{FabricID: 1, RootNodeID: 1, Label: "before", Store: st}
		a := NewFabricAuthority(faCA(t), nil)
		old, err := a.DefaultFabric(context.Background(), cfg, false)
		if err != nil {
			t.Fatal(err)
		}
		return a, st, cfg, old
	}
	check := func(t *testing.T, st *ca.MemoryStore, rotated *Fabric) {
		t.Helper()
		rec, _, _ := st.LoadFabric(context.Background())
		if !bytes.Equal(rec.NOC, rotated.Identity.NOC) || rec.Label != "after" {
			t.Errorf("stored label %q, the rotated NOC kept: %v; want %q and true", rec.Label, bytes.Equal(rec.NOC, rotated.Identity.NOC), "after")
		}
	}
	t.Run("after the rotation", func(t *testing.T) {
		t.Parallel()
		a, st, cfg, old := setup(t)
		rotated, err := a.DefaultFabric(context.Background(), cfg, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := old.SetLabel(context.Background(), "after"); err != nil {
			t.Fatal(err)
		}
		check(t, st, rotated)
	})
	t.Run("while the rotation saves", func(t *testing.T) {
		t.Parallel()
		a, st, cfg, old := setup(t)
		entered, release := make(chan struct{}), make(chan struct{})
		cfg.Store = &onceBlockingStore{FabricStore: st, entered: entered, release: release}
		var rotated *Fabric
		var rotateErr, labelErr error
		var wg sync.WaitGroup
		wg.Go(func() { rotated, rotateErr = a.DefaultFabric(context.Background(), cfg, true) })
		<-entered
		wg.Go(func() { labelErr = old.SetLabel(context.Background(), "after") })
		othersRun(func() bool { return false }) // SetLabel is under way
		close(release)
		wg.Wait()
		if rotateErr != nil || labelErr != nil {
			t.Fatal(rotateErr, labelErr)
		}
		check(t, st, rotated)
	})
}

// TestSetLabelOnAnotherFabricsRecord: when the store holds another fabric by
// now, a label set on the old one is refused and the record stays.
func TestSetLabelOnAnotherFabricsRecord(t *testing.T) {
	t.Parallel()
	st, authority := &ca.MemoryStore{}, faCA(t)
	old, err := NewFabric(context.Background(), authority, FabricConfig{FabricID: 1, RootNodeID: 1, Store: st})
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewFabric(context.Background(), authority, FabricConfig{FabricID: 1, RootNodeID: 1})
	if err != nil {
		t.Fatal(err)
	}
	rec := fabricRecord(other, authority)
	if err := st.SaveFabric(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if err := old.SetLabel(context.Background(), "mine"); !errors.Is(err, ErrFabricMismatch) || old.CurrentLabel() != "" {
		t.Errorf("SetLabel = %v, label %q; want ErrFabricMismatch and the label unchanged", err, old.CurrentLabel())
	}
	if after, _, _ := st.LoadFabric(context.Background()); !reflect.DeepEqual(after, rec) {
		t.Error("the other fabric's record changed")
	}
}

// TestSetLabelOnAnEmptiedStore: a label set on a fabric whose store was
// emptied since is refused; the operational key does not come back into it.
func TestSetLabelOnAnEmptiedStore(t *testing.T) {
	t.Parallel()
	st := &emptiedFabricStore{st: &ca.MemoryStore{}}
	f, err := NewFabric(context.Background(), faCA(t), FabricConfig{FabricID: 1, RootNodeID: 1, Label: "before", Store: st})
	if err != nil {
		t.Fatal(err)
	}
	st.empty()
	if err := f.SetLabel(context.Background(), "after"); !errors.Is(err, ErrFabricMismatch) || f.CurrentLabel() != "before" {
		t.Errorf("SetLabel = %v, label %q; want ErrFabricMismatch and the label unchanged", err, f.CurrentLabel())
	}
	if _, found, _ := st.LoadFabric(context.Background()); found {
		t.Error("the label put the fabric back into the emptied store")
	}
}

// emptiedFabricStore is a MemoryStore a test can empty.
type emptiedFabricStore struct {
	mu sync.Mutex
	st *ca.MemoryStore
}

func (s *emptiedFabricStore) LoadFabric(ctx context.Context) (ca.FabricRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.LoadFabric(ctx)
}

func (s *emptiedFabricStore) SaveFabric(ctx context.Context, r ca.FabricRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.SaveFabric(ctx, r)
}

func (s *emptiedFabricStore) empty() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st = &ca.MemoryStore{}
}

// TestFailedSaveLeavesTheRecord: whatever is minted or renewed, a save that
// fails leaves what was stored. A fabric that holds a key and a certificate is
// returned with them; one without returns none.
func TestFailedSaveLeavesTheRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, st *countingFabricStore)
		open    func(a *FabricAuthority, cfg FabricConfig) (*Fabric, error)
		goesOn  bool
	}{
		"rotation": {nil, func(a *FabricAuthority, cfg FabricConfig) (*Fabric, error) {
			return a.DefaultFabric(context.Background(), cfg, true)
		}, true},
		"reissue": {func(t *testing.T, st *countingFabricStore) { t.Helper(); storeLegacyNOC(t, &st.MemoryStore) }, func(a *FabricAuthority, cfg FabricConfig) (*Fabric, error) {
			return a.DefaultFabric(context.Background(), cfg, false)
		}, true},
		"minted at load": {func(t *testing.T, st *countingFabricStore) {
			t.Helper()
			rec, _, _ := st.LoadFabric(context.Background())
			rec.KeyPair, rec.NOC = nil, nil
			if err := st.MemoryStore.SaveFabric(context.Background(), rec); err != nil {
				t.Fatal(err)
			}
		}, func(a *FabricAuthority, cfg FabricConfig) (*Fabric, error) {
			return NewFabric(context.Background(), a.CA(), cfg)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			authority, st := countingStoreWithLabel(t, "label", nil)
			if tc.prepare != nil {
				tc.prepare(t, st)
			}
			before, _, _ := st.LoadFabric(context.Background())
			st.mu.Lock()
			st.fail = true
			st.mu.Unlock()
			f, err := tc.open(NewFabricAuthority(authority, nil), FabricConfig{Store: st})
			switch {
			case !tc.goesOn:
				if f != nil || !errors.Is(err, errSaveRefused) {
					t.Errorf("fabric %v, %v; want none and the store's error", f != nil, err)
				}
			case err != nil:
				t.Errorf("%v; want the stored fabric", err)
			case !bytes.Equal(f.Identity.NOC, before.NOC):
				t.Error("the fabric's certificate is not the stored one")
			}
			if after, _, _ := st.LoadFabric(context.Background()); !reflect.DeepEqual(after, before) {
				t.Error("the stored record changed")
			}
		})
	}
	t.Run("creation", func(t *testing.T) {
		t.Parallel()
		st := &countingFabricStore{fail: true}
		f, err := NewFabricAuthority(faCA(t), nil).CreateFabric(context.Background(), FabricConfig{FabricID: 1, RootNodeID: 1, Store: st})
		if f != nil || !errors.Is(err, errSaveRefused) {
			t.Errorf("fabric %v, %v; want none and the store's error", f != nil, err)
		}
	})
}
