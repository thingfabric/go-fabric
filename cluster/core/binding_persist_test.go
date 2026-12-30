// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
)

// bindingStore is a stored Binding list.
type bindingStore struct {
	mu      sync.Mutex
	list    []bindingdef.TargetStruct
	saves   int
	failing bool
}

func (s *bindingStore) load(context.Context) ([]bindingdef.TargetStruct, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list), nil
}

func (s *bindingStore) save(_ context.Context, l []bindingdef.TargetStruct) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing {
		return errors.New("disk full")
	}
	s.list, s.saves = slices.Clone(l), s.saves+1
	if s.list == nil {
		s.list = []bindingdef.TargetStruct{}
	}
	return nil
}

func (s *bindingStore) stored() []bindingdef.TargetStruct {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// config persists through s; the node's fabric list holds fabrics 1 to 4
// (a persisted Binding takes a request's write only for a listed
// fabric).
func (s *bindingStore) config() core.BindingConfig {
	return core.BindingConfig{Version: versiontest.Profile(), Load: s.load, Save: s.save, Fabrics: fabricList{1, 2, 3, 4}}
}

// TestBindingPersist: a write is saved, a new server restores it before
// anything registers, RemoveFabric is saved, a stored empty list
// restores as empty and nothing stored keeps the server's list.
func TestBindingPersist(t *testing.T) {
	t.Parallel()
	st := &bindingStore{}
	b := sourcedBinding()
	if err := b.Persist(context.Background(), st.config()); err != nil {
		t.Fatal(err)
	}
	entries := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(6))}}
	if _, err := b.MatterWrite(fabricCtx(1), 0, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := b.MatterWrite(fabricCtx(2), 0, []bindingdef.TargetStruct{{Group: new(datatype.GroupID(3))}}); err != nil {
		t.Fatal(err)
	}
	if got := st.stored(); len(got) != 2 || got[0].FabricIndex != 1 || *got[1].Group != 3 {
		t.Fatalf("stored %+v", got)
	}

	// The restart: a new server restores the list before an observer
	// registers (BindingServer.ts:120-125).
	restarted := sourcedBinding()
	if err := restarted.Persist(context.Background(), st.config()); err != nil {
		t.Fatal(err)
	}
	if got := coreEntries(restarted); !reflect.DeepEqual(got, st.stored()) {
		t.Fatalf("restored %+v, stored %+v", got, st.stored())
	}

	// A removed fabric's entries are saved gone.
	if err := restarted.MatterDropFabric(context.Background(), 1); err != nil {
		t.Error(err)
	}
	if got := st.stored(); len(got) != 1 || got[0].FabricIndex != 2 {
		t.Fatalf("stored after RemoveFabric %+v", got)
	}
	saves := st.saves
	if err := restarted.MatterDropFabric(context.Background(), 9); err != nil { // nothing to remove: nothing saved
		t.Error(err)
	}
	if st.saves != saves {
		t.Fatal("a RemoveFabric that removed nothing saved")
	}

	// Nothing stored keeps the list; a stored empty list empties it.
	kept := sourcedBinding()
	if _, err := kept.MatterWrite(fabricCtx(1), 0, entries); err != nil {
		t.Fatal(err)
	}
	if err := kept.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Load: func(_ context.Context) ([]bindingdef.TargetStruct, error) { return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	if len(coreEntries(kept)) != 1 {
		t.Fatal("nothing stored replaced the list")
	}
	r := &changeRecorder{}
	kept.OnChange(r.fn)
	if err := kept.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Load: func(_ context.Context) ([]bindingdef.TargetStruct, error) { return []bindingdef.TargetStruct{}, nil }}); err != nil {
		t.Fatal(err)
	}
	if len(coreEntries(kept)) != 0 || len(r.take()) != 1 {
		t.Fatal("a stored empty list was not restored, or the observers did not hear it")
	}
	// Without Save, nothing is stored and the write commits.
	if _, err := kept.MatterWrite(fabricCtx(1), 0, entries); err != nil || len(coreEntries(kept)) != 1 {
		t.Fatalf("write without Save: %v", err)
	}
}

// TestBindingPersistFailures: a failed Load installs nothing; a failed
// Save refuses the write and changes nothing; RemoveFabric drops the
// entries whatever the save answers.
func TestBindingPersistFailures(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	if err := b.Persist(context.Background(), core.BindingConfig{
		Version: versiontest.Profile(),
		Load:    func(_ context.Context) ([]bindingdef.TargetStruct, error) { return nil, errors.New("corrupt") },
		Save: func(context.Context, []bindingdef.TargetStruct) error {
			t.Error("Save installed by a failed Persist")
			return nil
		},
	}); err == nil {
		t.Fatal("a failed Load restored")
	}
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(2)), Endpoint: new(datatype.EndpointNumber(1))}}); err != nil {
		t.Fatal(err)
	}

	st := &bindingStore{}
	if err := b.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Save: st.save}); err != nil {
		t.Fatal(err)
	}
	st.failing = true
	r := &changeRecorder{}
	b.OnChange(r.fn)
	if _, err := b.MatterWrite(fabricCtx(1), 0, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(1))}}); err == nil {
		t.Fatal("a write whose save failed committed")
	}
	if got := coreEntries(b); len(got) != 1 || *got[0].Node != 2 || len(r.take()) != 0 {
		t.Fatalf("a refused write changed the list: %+v", got)
	}
	// The drop answers the failed save and still drops the entries.
	if err := b.MatterDropFabric(context.Background(), 1); err == nil {
		t.Error("MatterDropFabric hid the failed save")
	}
	if len(coreEntries(b)) != 0 {
		t.Fatal("MatterDropFabric kept a removed fabric's entries when the save failed")
	}
}
