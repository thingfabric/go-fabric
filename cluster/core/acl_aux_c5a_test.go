// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// failOnceAuxSourceA1 is a deferAuxSource whose next AuxiliaryACL, once
// armed, fails.
type failOnceAuxSourceA1 struct {
	*deferAuxSource
	fail atomic.Bool
}

func (s *failOnceAuxSourceA1) AuxiliaryACL(ctx context.Context, f datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if s.fail.CompareAndSwap(true, false) {
		return nil, errInjectedIO
	}
	return s.deferAuxSource.AuxiliaryACL(ctx, f)
}

// TestAuxiliarySyncOwedByAFailedReadRunsAtTheNextReadA1: a change of
// fabric 1's auxiliary entries whose synchronisation fails to read the
// source is owed, not dropped: the next read of the cluster runs it — the
// DataVersion that read serves has moved — and its AuxiliaryAccessUpdated
// names the node of the change's own request, not the reader's.
func TestAuxiliarySyncOwedByAFailedReadRunsAtTheNextReadA1(t *testing.T) {
	t.Parallel()
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: newFakeStore()})
	if err != nil {
		t.Fatal(err)
	}
	ev := &deferAuxEvents{got: map[uint8]*datatype.NodeID{}}
	ac.SetMatterEventEmitter(ev)
	src := &failOnceAuxSourceA1{deferAuxSource: &deferAuxSource{}}
	ac.RegisterAuxiliaryProvider(context.Background(), src)
	const adminA, reader = 0xA1, 0xB2
	ctxA := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: adminA})
	src.fail.Store(true)
	src.add(ctxA, 1, true) // the change's synchronisation fails
	ev.mu.Lock()
	_, early := ev.got[1]
	ev.mu.Unlock()
	if early {
		t.Fatal("the failed synchronisation fired an event")
	}
	v0 := ac.MatterDataVersion()

	readCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: reader, FabricFiltered: true})
	if _, ok := ac.MatterRead(readCtx, 0x0000); !ok {
		t.Fatal("the Acl read failed")
	}
	if v := ac.MatterDataVersion(); v == v0 {
		t.Error("the next read left the DataVersion where the failed synchronisation left it")
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	a, fired := ev.got[1]
	switch {
	case !fired:
		t.Error("the owed synchronisation fired no AuxiliaryAccessUpdated for fabric 1")
	case a == nil || *a != adminA:
		t.Errorf("fabric 1's AuxiliaryAccessUpdated names %v, want the change's node %#x", a, adminA)
	}
}
