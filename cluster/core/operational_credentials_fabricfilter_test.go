// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/core"
	mstore "thingfabric.dev/go-fabric/store"
)

// TestFabricFilteredFabricsRead — when the request has
// FabricFiltered=true and fabricIndex=2, MatterRead(Fabrics)
// returns only the fabric with FabricIndex==2.
// Mirrors matter.js at 2fc8945be: the server keeps every fabric in its state
// (packages/node/src/behaviors/operational-credentials/
// OperationalCredentialsServer.ts:531-539) and a fabric-filtered read sees
// the accessing fabric's entries
// (packages/node/src/behavior/state/managed/values/ListManager.ts:616-628).
func TestFabricFilteredFabricsRead(t *testing.T) {
	t.Parallel()

	fs := newFakeStore()
	// Pre-populate two fabrics so both paths are exercised.
	ctx := context.Background()
	idx1, err := fs.AddFabric(ctx, mstore.FabricRecord{
		FabricID:      0xAAAA0001,
		NodeID:        0xBBBB0001,
		RootPublicKey: []byte{0x04, 0x01},
		VendorID:      0x1234,
		Label:         "fabric-one",
	})
	if err != nil {
		t.Fatalf("AddFabric(1): %v", err)
	}
	idx2, err := fs.AddFabric(ctx, mstore.FabricRecord{
		FabricID:      0xAAAA0002,
		NodeID:        0xBBBB0002,
		RootPublicKey: []byte{0x04, 0x02},
		VendorID:      0x5678,
		Label:         "fabric-two",
	})
	if err != nil {
		t.Fatalf("AddFabric(2): %v", err)
	}

	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, FailSafe: core.FixedFailSafe(0, false), SupportedFabrics: 5})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	t.Run("filtered_returns_own_fabric_only", func(t *testing.T) {
		t.Parallel()
		ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx2, FabricFiltered: true})
		v, ok := oc.MatterRead(ctx2, 0x0001 /* opcredsAttrFabrics */)
		if !ok {
			t.Fatal("MatterRead(Fabrics): ok=false")
		}
		fabrics, ok := v.([]opcredsdef.FabricDescriptorStruct)
		if !ok {
			t.Fatalf("expected []FabricDescriptorStruct, got %T", v)
		}
		if len(fabrics) != 1 {
			t.Fatalf("filtered list length: got %d, want 1", len(fabrics))
		}
		if fabrics[0].FabricIndex != idx2 {
			t.Errorf("FabricIndex: got %d, want %d", fabrics[0].FabricIndex, idx2)
		}
		if fabrics[0].Label != "fabric-two" {
			t.Errorf("Label: got %q, want %q", fabrics[0].Label, "fabric-two")
		}
	})

	t.Run("unfiltered_returns_all_fabrics", func(t *testing.T) {
		t.Parallel()
		ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx1})
		v, ok := oc.MatterRead(ctx2, 0x0001 /* opcredsAttrFabrics */)
		if !ok {
			t.Fatal("MatterRead(Fabrics) unfiltered: ok=false")
		}
		fabrics, ok := v.([]opcredsdef.FabricDescriptorStruct)
		if !ok {
			t.Fatalf("expected []FabricDescriptorStruct, got %T", v)
		}
		if len(fabrics) != 2 {
			t.Fatalf("unfiltered list length: got %d, want 2", len(fabrics))
		}
	})

	t.Run("fabricIndex_zero_filtered_returns_no_fabric", func(t *testing.T) {
		t.Parallel()
		// fabricIndex==0 is a session with no fabric yet (PASE before
		// AddNOC). matter.js ListManager FabricFilteredListProxyHandler
		// filters a fabric-filtered read to `session.fabric`, which such a
		// session does not have: the list is empty.
		ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true})
		v, ok := oc.MatterRead(ctx2, 0x0001 /* opcredsAttrFabrics */)
		if !ok {
			t.Fatal("MatterRead(Fabrics) pase: ok=false")
		}
		fabrics, ok := v.([]opcredsdef.FabricDescriptorStruct)
		if !ok {
			t.Fatalf("expected []FabricDescriptorStruct, got %T", v)
		}
		if len(fabrics) != 0 {
			t.Fatalf("PASE fabric-filtered list length: got %d, want 0", len(fabrics))
		}
	})

	t.Run("fabricIndex_zero_unfiltered_returns_all_fabrics", func(t *testing.T) {
		t.Parallel()
		// FabricDescriptorStruct carries no fabric-sensitive field, so
		// an unfiltered read shows every fabric whole, to a fabric-less
		// session too (matter.js ListManager createProxy).
		ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
		v, ok := oc.MatterRead(ctx2, 0x0001 /* opcredsAttrFabrics */)
		if !ok {
			t.Fatal("MatterRead(Fabrics) pase unfiltered: ok=false")
		}
		fabrics, ok := v.([]opcredsdef.FabricDescriptorStruct)
		if !ok {
			t.Fatalf("expected []FabricDescriptorStruct, got %T", v)
		}
		if len(fabrics) != 2 {
			t.Fatalf("PASE unfiltered list length: got %d, want 2", len(fabrics))
		}
	})

	t.Run("non_fabric_attr_forwards_to_matterread", func(t *testing.T) {
		t.Parallel()
		// SupportedFabrics (0x0002) is not fabric-scoped; it must still
		// be readable via MatterRead.
		ctx2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx1, FabricFiltered: true})
		v, ok := oc.MatterRead(ctx2, 0x0002 /* opcredsAttrSupportedFabrics */)
		if !ok {
			t.Fatal("MatterRead(SupportedFabrics): ok=false")
		}
		sf, ok := v.(uint8)
		if !ok {
			t.Fatalf("expected uint8, got %T", v)
		}
		if sf < 5 {
			t.Errorf("SupportedFabrics: got %d, want >= 5 (spec floor)", sf)
		}
	})

	_ = idx1 // suppress unused-variable lint
}
