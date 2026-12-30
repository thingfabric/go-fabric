// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// brittleAuxSource is a deferAuxSource whose reads fail while down is set.
type brittleAuxSource struct {
	deferAuxSource
	down atomic.Bool
}

func (s *brittleAuxSource) AuxiliaryACL(ctx context.Context, f datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if s.down.Load() {
		return nil, errors.New("source down")
	}
	return s.deferAuxSource.AuxiliaryACL(ctx, f)
}

// twoChangesRig is an AccessControl server over a brittleAuxSource, whose
// events are recorded per fabric.
type twoChangesRig struct {
	ac  *core.AccessControl
	src *brittleAuxSource
	ev  *deferAuxEvents
}

func newTwoChangesRig(t *testing.T) *twoChangesRig {
	t.Helper()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	r := &twoChangesRig{ac: ac, src: &brittleAuxSource{}, ev: &deferAuxEvents{got: map[uint8]*datatype.NodeID{}}}
	ac.SetMatterEventEmitter(r.ev)
	ac.RegisterAuxiliaryProvider(context.Background(), r.src)
	return r
}

// admin is the context of a request node makes on fabric.
func admin(fabric datatype.FabricIndex, node datatype.NodeID) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: node})
}

// owe makes a change of fabric whose synchronisation fails.
func (r *twoChangesRig) owe(ctx context.Context, fabric datatype.FabricIndex) {
	r.src.down.Store(true)
	r.src.add(ctx, fabric, true)
	r.src.down.Store(false)
}

func (r *twoChangesRig) named(t *testing.T, fabric uint8, want datatype.NodeID) {
	t.Helper()
	r.ev.mu.Lock()
	defer r.ev.mu.Unlock()
	switch got, fired := r.ev.got[fabric]; {
	case !fired:
		t.Errorf("fabric %d: no event", fabric)
	case want == 0 && got != nil:
		t.Errorf("fabric %d: the event names node %#x, want none", fabric, *got)
	case want != 0 && (got == nil || *got != want):
		t.Errorf("fabric %d: the event names %v, want node %#x", fabric, got, want)
	}
}

// TestAuxiliaryTwoChangesOfOneFabric: one event for two changes of a fabric
// names the later one's administrator, inside a batch and outside, also when
// the synchronisation of the first failed. A command that closes a batch and
// signalled no change of the fabric takes no one's place.
func TestAuxiliaryTwoChangesOfOneFabric(t *testing.T) {
	t.Parallel()
	const first, second = 0xA1, 0xA2
	t.Run("both in one batch", func(t *testing.T) {
		t.Parallel()
		r := newTwoChangesRig(t)
		r.ac.BeginAuxiliaryBatch()
		r.src.add(admin(1, first), 1, true)
		r.src.add(admin(1, second), 1, true)
		r.ac.EndAuxiliaryBatch(admin(2, 0xB1))
		r.named(t, 1, second)
	})
	t.Run("a failed one, then one in a batch", func(t *testing.T) {
		t.Parallel()
		r := newTwoChangesRig(t)
		r.owe(admin(1, first), 1)
		r.ac.BeginAuxiliaryBatch()
		r.src.add(admin(1, second), 1, true)
		r.ac.EndAuxiliaryBatch(admin(2, 0xB1))
		r.named(t, 1, second)
	})
	t.Run("a failed one, then one outside a batch", func(t *testing.T) {
		t.Parallel()
		r := newTwoChangesRig(t)
		r.owe(admin(1, first), 1)
		r.src.add(admin(1, second), 1, true)
		r.named(t, 1, second)
	})
	t.Run("a failed one, then a batch without one", func(t *testing.T) {
		t.Parallel()
		r := newTwoChangesRig(t)
		r.owe(admin(1, first), 1)
		r.ac.BeginAuxiliaryBatch()
		r.ac.EndAuxiliaryBatch(admin(1, second))
		r.named(t, 1, first)
	})
}

// TestAuxiliaryNestedBatchesNameEachFabricsOwn: one synchronisation closes
// two batches; each fabric's event names its own request's node.
func TestAuxiliaryNestedBatchesNameEachFabricsOwn(t *testing.T) {
	t.Parallel()
	r := newTwoChangesRig(t)
	r.ac.BeginAuxiliaryBatch()
	r.ac.BeginAuxiliaryBatch()
	r.src.add(admin(1, 0xA1), 1, true)
	r.ac.EndAuxiliaryBatch(admin(1, 0xA1))
	if len(r.ev.got) != 0 {
		t.Fatal("the inner batch's end synchronised")
	}
	r.src.add(admin(2, 0xB1), 2, true)
	r.ac.EndAuxiliaryBatch(admin(2, 0xB1))
	r.named(t, 1, 0xA1)
	r.named(t, 2, 0xB1)
}

// TestAuxiliaryNewFabricAtADroppedIndex: a change of a fabric dropped before
// its owed synchronisation runs names nobody in the event of the fabric that
// has the index afterwards, and the read that settles the debt names itself
// neither.
func TestAuxiliaryNewFabricAtADroppedIndex(t *testing.T) {
	t.Parallel()
	r := newTwoChangesRig(t)
	r.src.add(admin(2, 0xB1), 2, true) // a baseline, so that every change is told
	r.owe(admin(1, 0xA1), 1)
	if err := r.ac.MatterDropFabric(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	r.ac.MatterRead(admin(1, 0xC1), spec.AttrClusterRevision)
	r.named(t, 1, 0)
}
