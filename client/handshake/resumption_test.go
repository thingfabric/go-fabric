// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package handshake_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
)

// TestMemoryResumptionStore_DeleteForgetsThePeer: DeleteResumptionRecord
// removes a peer's record and reports whether there was one (matter.js
// SessionManager.deleteResumptionRecord, session/SessionManager.ts:565-577
// at effbe2151); the record handed out is a copy.
func TestMemoryResumptionStore_DeleteForgetsThePeer(t *testing.T) {
	t.Parallel()
	store := &handshake.MemoryResumptionStore{}
	peer := exchange.PeerAddress{FabricIndex: 1, NodeID: 42}
	if ok, err := store.DeleteResumptionRecord(context.Background(), peer); err != nil || ok {
		t.Fatalf("delete of an unknown peer = %v, %v; want false, nil", ok, err)
	}
	rec := handshake.ResumptionRecord{Peer: peer, SharedSecret: []byte{1, 2, 3}, ResumptionID: make([]byte, 16), CaseAuthenticatedTags: []uint32{0x0001_0001}}
	if err := store.SaveResumptionRecord(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	got, ok, _ := store.FindResumptionRecord(context.Background(), peer)
	if !ok || got.CaseAuthenticatedTags[0] != 0x0001_0001 {
		t.Fatalf("find = %+v, %v", got, ok)
	}
	got.SharedSecret[0] = 9
	if again, _, _ := store.FindResumptionRecord(context.Background(), peer); again.SharedSecret[0] != 1 {
		t.Error("the record handed out shares its secret with the store")
	}
	if ok, err := store.DeleteResumptionRecord(context.Background(), peer); err != nil || !ok {
		t.Fatalf("delete = %v, %v; want true, nil", ok, err)
	}
	if _, ok, _ := store.FindResumptionRecord(context.Background(), peer); ok {
		t.Error("the record survived its deletion")
	}
}
