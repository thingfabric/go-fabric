// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// deferAuxSource is an auxiliary ACL source whose entries a test sets and
// whose change it signals.
type deferAuxSource struct {
	mu      sync.Mutex
	entries []contract.ACLEntry
	fn      func(context.Context, datatype.FabricIndex)
}

func (s *deferAuxSource) AuxiliaryACL(context.Context, datatype.FabricIndex) ([]contract.ACLEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.ACLEntry(nil), s.entries...), nil
}

func (s *deferAuxSource) Fabrics(context.Context) ([]datatype.FabricIndex, error) {
	return []datatype.FabricIndex{1, 2}, nil
}

func (s *deferAuxSource) OnGroupcastChanged(fn func(context.Context, datatype.FabricIndex)) {
	s.mu.Lock()
	s.fn = fn
	s.mu.Unlock()
}

func (s *deferAuxSource) add(ctx context.Context, fabric datatype.FabricIndex, signal bool) {
	s.mu.Lock()
	s.entries = append(s.entries, contract.ACLEntry{FabricIndex: fabric, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeGroup, Subjects: []uint64{uint64(fabric)}})
	fn := s.fn
	s.mu.Unlock()
	if signal {
		fn(ctx, fabric)
	}
}

type deferAuxEvents struct {
	mu  sync.Mutex
	got map[uint8]*datatype.NodeID
}

func (e *deferAuxEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, data any, _ contract.EventPriority) {
	if ev, ok := data.(acldef.AuxiliaryAccessUpdatedEvent); ok {
		e.mu.Lock()
		e.got[uint8(ev.FabricIndex)] = nodeOrNil(ev.AdminNodeId)
		e.mu.Unlock()
	}
}

// A change of fabric 2 signalled while a Groupcast command of fabric 1
// holds the auxiliary batch open: fabric 2's AuxiliaryAccessUpdated names
// the node of fabric 2's own request, never fabric 1's administrator.
func TestAuxiliaryEventOfADeferredChangeNamesItsOwnNode(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	ev := &deferAuxEvents{got: map[uint8]*datatype.NodeID{}}
	ac.SetMatterEventEmitter(ev)
	src := &deferAuxSource{}
	ac.RegisterAuxiliaryProvider(context.Background(), src)
	const adminA, adminB = 0xA1, 0xB2
	ctxA := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: adminA})
	ctxB := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: adminB})
	ac.BeginAuxiliaryBatch()
	src.add(ctxB, 2, true)  // another source's change of fabric 2, deferred
	src.add(ctxA, 1, false) // the batch's own change of fabric 1
	ac.EndAuxiliaryBatch(ctxA)
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if a := ev.got[1]; a == nil || *a != adminA {
		t.Errorf("fabric 1's event names %v, want the closing command's node %#x", a, adminA)
	}
	if a := ev.got[2]; a == nil || *a != adminB {
		t.Errorf("fabric 2's event names %v, want its own change's node %#x", a, adminB)
	}
}

// A change signalled without a request — GroupKeyManagement's retry of a
// stale group state — while a Groupcast command's batch is open does not
// displace the context the command's own change recorded: the event still
// names the command's node.
func TestAuxiliaryChangeWithoutARequestKeepsTheBatchsNode(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	ev := &deferAuxEvents{got: map[uint8]*datatype.NodeID{}}
	ac.SetMatterEventEmitter(ev)
	src := &deferAuxSource{}
	ac.RegisterAuxiliaryProvider(context.Background(), src)
	const adminA = 0xA1
	ctxA := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: adminA})
	ac.BeginAuxiliaryBatch()
	src.add(ctxA, 1, true)                 // the command's own change
	src.add(context.Background(), 1, true) // a retry's notification
	ac.EndAuxiliaryBatch(ctxA)
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if a := ev.got[1]; a == nil || *a != adminA {
		t.Errorf("fabric 1's event names %v, want the command's node %#x", a, adminA)
	}
}

// nodeOrNil is a nullable node id as a pointer, nil for null.
func nodeOrNil(n spec.Nullable[datatype.NodeID]) *datatype.NodeID {
	if n.Null {
		return nil
	}
	return &n.Value
}
