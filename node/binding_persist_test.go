// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// TestNodeBindingPersisted: the Binding list of a switch is kept across a
// restart on the node's database (the attribute is nonvolatile,
// binding.element.ts:21-25): a write is restored by the next node.New on
// the database, before the binding manager attaches the server; a removed
// fabric's entries stay removed. Fabrics 1 and 2 are in the table: the
// node drops the entries of a fabric it does not hold at start.
func TestNodeBindingPersisted(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	boot := func() (*node.Node, *mattercore.Binding) {
		t.Helper()
		n := newNode(t, minimalConfig(db))
		sw, err := device.NewOnOffLightSwitch(context.Background(), device.Options{StableKey: endpoint.StringKey("switch"), Name: "switch"})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Aggregator().Add(ctx, sw); err != nil {
			t.Fatal(err)
		}
		// The fixture's fabrics carry no CASE identity: Start reports them (ErrStartIncomplete) and runs.
		if err := n.Start(ctx); err != nil && !errors.Is(err, node.ErrStartIncomplete) {
			t.Fatal(err)
		}
		b, _ := sw.Binding().Underlying().(*mattercore.Binding)
		return n, b
	}

	n, b := boot()
	for i := range 2 {
		rec := store.FabricRecord{FabricIndex: datatype.FabricIndex(i + 1), FabricID: datatype.FabricID(0x0A00 + i), NodeID: datatype.NodeID(0x0B00 + i), VendorID: 0xFFF1, RootPublicKey: make([]byte, 65), CompressedID: [8]byte{byte(i + 1)}}
		if _, err := n.Store().AddFabric(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	entries := []mattercore.TargetStruct{
		{Node: 2, Endpoint: 3, Cluster: 6, FabricIndex: 1},
		{Group: 0x0101, FabricIndex: 1},
		{Node: 4, Endpoint: 1, FabricIndex: 2},
		// Endpoint 0 and cluster 0 (Identify) named explicitly survive
		// the restart (core.TargetStruct's presence flags).
		{Node: 5, Endpoint: 0, EndpointPresent: true, Cluster: 0, ClusterPresent: true, FabricIndex: 2},
	}
	if _, err := b.MatterWrite(ctx, bindingdef.AttrBinding, entries); err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	n, b = boot()
	if got := coreEntries(b); !slices.Equal(got, entries) {
		t.Fatalf("restored %+v, want %+v", got, entries)
	}
	node.RemoveFabricBindings(n, 1)
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	_, b = boot()
	if got := coreEntries(b); !slices.Equal(got, entries[2:]) {
		t.Fatalf("after RemoveFabric restored %+v, want %+v", got, entries[2:])
	}
}
