// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2025 Project CHIP Authors, Copyright 2019 Google LLC, Copyright 2013-2018 Nest Labs, Inc, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// bindingTableSize is connectedhomeip's Binding::Table::kMaxBindingEntries:
// CHIP_CONFIG_MAX_BINDING_ENTRIES_PER_FABRIC (4) times CHIP_CONFIG_MAX_FABRICS
// (16) (src/app/clusters/bindings/binding-table.h:135-136,
// src/lib/core/CHIPConfig.h:1149 and CHIPConfig.h:799 at 043d5633).
const bindingTableSize = 4 * 16

// groupTargets is n group entries, groups first to first+n-1.
func groupTargets(first, n int) []bindingdef.TargetStruct {
	out := make([]bindingdef.TargetStruct, 0, n)
	for i := range n {
		out = append(out, bindingdef.TargetStruct{Group: new(datatype.GroupID(first + i))}) //nolint:gosec // the test's groups stay far below 65536
	}
	return out
}

// bindingWriteStatus is the IM status of a Binding write's error.
func bindingWriteStatus(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	var s interface{ MatterStatusCode() contract.Status }
	if errors.As(err, &s) {
		return s.MatterStatusCode()
	}
	return contract.StatusFailure
}

// bindingFabricShare is a fabric's share of the table
// (bindingMaxEntriesPerFabric): a quarter.
const bindingFabricShare = bindingTableSize / 4

// TestBinding_ListIsBounded: the Binding list takes at most the table size of entries,
// every fabric's together, and a write that would pass it is answered RESOURCE_EXHAUSTED
// and changes nothing — connectedhomeip's check of a write
// (src/app/clusters/bindings/BindingCluster.cpp:101-102 at 043d5633: the table's size,
// less the accessing fabric's entries on the endpoint, plus the written ones, within
// kMaxBindingEntries). A write that does not grow the list is taken. Four fabrics at their
// full share fill the table.
func TestBinding_ListIsBounded(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	fabric := func(idx uint8) context.Context {
		return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(idx), FabricFiltered: true})
	}
	for f := uint8(1); f <= 4; f++ {
		if _, err := b.MatterWrite(fabric(f), 0x0000, groupTargets(1, bindingFabricShare)); err != nil {
			t.Fatalf("fabric %d writes its %d entries: %v", f, bindingFabricShare, err)
		}
	}
	if st := bindingWriteStatus(func() error { _, err := b.MatterWrite(fabric(5), 0x0000, groupTargets(1, 1)); return err }()); st != contract.StatusResourceExhausted {
		t.Fatalf("fabric 5 writes one entry past the table: status %v, want RESOURCE_EXHAUSTED", st)
	}
	if v, _ := b.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); len(v.([]bindingdef.TargetStruct)) != bindingTableSize {
		t.Fatalf("the refused write changed the list: %d entries", len(v.([]bindingdef.TargetStruct)))
	}
	if _, err := b.MatterWrite(fabric(1), 0x0000, groupTargets(1, bindingFabricShare-1)); err != nil {
		t.Fatalf("fabric 1 shortens its list by one: %v", err)
	}
	if _, err := b.MatterWrite(fabric(5), 0x0000, groupTargets(1, 1)); err != nil {
		t.Fatalf("fabric 5 writes the one entry the table has room for: %v", err)
	}
	if st := bindingWriteStatus(func() error {
		list := groupTargets(1, bindingTableSize+1)
		for i := range list {
			list[i].FabricIndex = 1 // a local writer states each entry's fabric
		}
		_, err := b.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, list)
		return err
	}()); st != contract.StatusResourceExhausted {
		t.Fatalf("a local writer's list past the table: status %v, want RESOURCE_EXHAUSTED", st)
	}
}

// One fabric cannot fill the table: its write past its share is
// RESOURCE_EXHAUSTED, a list ADD past it too, and another fabric still
// writes its own share.
func TestBinding_AFabricIsHeldToItsShare(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	fabric := func(idx uint8) context.Context {
		return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(idx), FabricFiltered: true})
	}
	if st := bindingWriteStatus(func() error {
		_, err := b.MatterWrite(fabric(1), 0x0000, groupTargets(1, bindingTableSize))
		return err
	}()); st != contract.StatusResourceExhausted {
		t.Fatalf("fabric 1 writes the whole table: status %v, want RESOURCE_EXHAUSTED", st)
	}
	if _, err := b.MatterWrite(fabric(1), 0x0000, groupTargets(1, bindingFabricShare)); err != nil {
		t.Fatalf("fabric 1 writes its share: %v", err)
	}
	if st := bindingWriteStatus(func() error {
		_, err := b.MatterWrite(im.WithListAppendWrite(fabric(1)), 0x0000, groupTargets(1, bindingFabricShare+1))
		return err
	}()); st != contract.StatusResourceExhausted {
		t.Fatalf("fabric 1 appends past its share: status %v, want RESOURCE_EXHAUSTED", st)
	}
	if _, err := b.MatterWrite(fabric(2), 0x0000, groupTargets(1, bindingFabricShare)); err != nil {
		t.Fatalf("fabric 2 writes its share: %v", err)
	}
}
