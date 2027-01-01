// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.23.0 v0.24.0 v0.39.0 v0.45.0 v0.51.0

package main

import (
	"bytes"
	"context"

	"thingfabric.dev/go-fabric/store"
)

var sealerKey = bytes.Repeat([]byte{0x42}, 32)

func sealer() store.Sealer {
	if variant() == "sealed" {
		return must1(store.NewAESGCMSealer(sealerKey))
	}
	return nil
}

func openStore(ctx context.Context, path string) (storePort, func()) {
	db := must1(store.OpenSQLite(path))
	if s := sealer(); s != nil {
		return must1(store.NewSealed(ctx, db, s)), func() { must(db.Close()) }
	}
	return store.New(db), func() { must(db.Close()) }
}

func writeVID(ctx context.Context, st storePort, exp *expectation) {
	must(st.UpdateFabricVendorVerification(ctx, 1, store.FabricVendorUpdate{SetVIDData: true, Statement: exp.VID.Statement, VVSC: exp.VID.VVSC}))
}

// writeKeyMap writes the map in an order that is not the groups' order.
func writeKeyMap(ctx context.Context, st storePort) {
	must(st.ReplaceGroupKeyMappings(ctx, 1, []store.GroupKeyMapping{{FabricIndex: 1, GroupID: 0x0102, GroupKeySetID: 42}, {FabricIndex: 1, GroupID: 0x0101, GroupKeySetID: 42}}))
}

// lastWrites leaves what a process that dies leaves: a fabric rolled back
// whose observers were not told, and one in the middle of its commissioning.
func lastWrites(ctx context.Context, st storePort, exp *expectation) {
	add := func(id byte) uint8 {
		rec := must1(st.GetFabric(ctx, 1))
		rec.FabricIndex, rec.FabricID, rec.NodeID, rec.Label = 0, 0xC0, 0x3003, ""
		rec.VIDVerificationStatement, rec.VVSC = nil, nil
		rec.RootPublicKey = append([]byte{4}, bytes.Repeat([]byte{id}, 64)...)
		rec.CompressedID[0] = id
		rec.Pending = store.FabricPendingAdd
		idx := must1(st.AddFabric(ctx, rec))
		kept := must1(st.GetIdentity(ctx, 1))
		kept.FabricIndex = idx
		must(st.UpsertIdentity(ctx, kept))
		return uint8(idx)
	}
	exp.OwedFabric = add(0xC1)
	rollback(ctx, st, exp.OwedFabric)
	exp.PendingFabric = add(0xC2)
}
