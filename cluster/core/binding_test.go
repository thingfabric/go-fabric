// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

func TestBinding_ClusterID(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	if got := b.MatterDescribe().ID; got != 0x001E {
		t.Fatalf("description ID = 0x%04X, want 0x001E", got)
	}
}

func TestBinding_ClusterRevision(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 1 {
		t.Fatalf("ClusterRevision = %v, want 1", v)
	}
}

func TestBinding_ReadInitiallyEmpty(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("Binding attr: ok=false")
	}
	list := v.([]bindingdef.TargetStruct)
	if len(list) != 0 {
		t.Fatalf("initial binding list len=%d, want 0", len(list))
	}
}

func TestBinding_WriteSetsList(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	targets := []bindingdef.TargetStruct{
		{Node: new(datatype.NodeID(1)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0006)), FabricIndex: 1},
		{Node: new(datatype.NodeID(3)), Group: new(datatype.GroupID(4)), FabricIndex: 1},
	}
	if _, err := b.MatterWrite(ctx, 0x0000, targets); err != nil {
		t.Fatalf("MatterWrite: %v", err)
	}
	v, ok := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("read after write: ok=false")
	}
	list := v.([]bindingdef.TargetStruct)
	if len(list) != 2 {
		t.Fatalf("binding list len=%d, want 2", len(list))
	}
	if *list[0].Node != 1 || *list[1].Group != 4 {
		t.Fatalf("unexpected binding values: %+v", list)
	}
}

func TestBinding_WriteWrongType(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, "not-a-slice")
	if specserver.StatusOf(err) != contract.StatusConstraintError {
		t.Fatalf("Binding of the wrong type: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusConstraintError)
	}
}

func TestBinding_WriteUnknownAttribute(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF, []bindingdef.TargetStruct{})
	if specserver.StatusOf(err) != contract.StatusUnsupportedAttribute {
		t.Fatalf("unknown attribute: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedAttribute)
	}
}

func TestBinding_ReadReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	targets := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(99)), FabricIndex: 1}}
	if _, err := b.MatterWrite(ctx, 0x0000, targets); err != nil {
		t.Fatalf("MatterWrite: %v", err)
	}
	v1, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	list1 := v1.([]bindingdef.TargetStruct)
	*list1[0].Node = 0xDEAD
	v2, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	list2 := v2.([]bindingdef.TargetStruct)
	if *list2[0].Node == 0xDEAD {
		t.Fatal("mutation of returned slice affected internal state")
	}
}

func TestBinding_InvokeReturnsError(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, cmdID := range []uint32{0x00, 0x01} {
		_, err := b.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

func TestBinding_ConcurrentReadWrite(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines * 2)

	for i := range goroutines {
		go func(i int) {
			defer wg.Done()
			targets := []bindingdef.TargetStruct{{Node: new(datatype.NodeID(i)), FabricIndex: 1}} //nolint:gosec // G115: i is a small goroutine index bounded by test parallelism count
			_, _ = b.MatterWrite(ctx, 0x0000, targets)
		}(i)
		go func() {
			defer wg.Done()
			_, _ = b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
		}()
	}
	wg.Wait()
}

func TestBinding_MatterReportable(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	list := b.MatterDescribe().Reportable
	// Binding (0x0000) must be listed per Matter §9.6.
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	if !have[0x0000] {
		t.Errorf("description Reportable missing Binding attr (0x0000); list = %v", list)
	}
}

func TestBinding_MatterAttributes(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	list := b.MatterDescribe().Attributes
	if len(list) == 0 {
		t.Fatal("description Attributes is empty — dispatcher falls back to reportable-only surface")
	}
	have := make(map[uint32]bool)
	for _, a := range list {
		have[uint32(a)] = true
	}
	if !have[0x0000] {
		t.Errorf("description Attributes missing Binding attr (0x0000); list = %v", list)
	}
}
