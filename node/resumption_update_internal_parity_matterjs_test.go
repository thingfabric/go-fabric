// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestUpdateNOCDropsResumptionRecordsParity pins that UpdateNOC's
// fabric-updated hook deletes the fabric's resumption records, so no peer
// resumes a session established under the replaced NOC. Mirrors matter.js
// packages/protocol/src/common/FailsafeContext.ts:171-174 (replaceFabric →
// SessionManager.deleteResumptionRecordsForFabric, SessionManager.ts:591).
// The node here holds only the store, an empty CASE identity table, a groups
// manager and an unstarted bridge, so the hook ends the fabric's (no) sessions
// after the drop and announces nothing (the identity reload fails).
func TestUpdateNOCDropsResumptionRecordsParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := memstore.New()
	idx, err := st.AddFabric(ctx, store.FabricRecord{FabricID: 1, NodeID: 2, RootPublicKey: append([]byte{0x04}, bytes.Repeat([]byte{1}, 64)...)})
	if err != nil {
		t.Fatalf("AddFabric: %v", err)
	}
	rec := store.ResumptionRecord{FabricIndex: idx, PeerNodeID: 7, ResumptionID: bytes.Repeat([]byte{2}, 16), SharedSecret: bytes.Repeat([]byte{3}, 32)}
	if err := st.UpsertResumption(ctx, rec); err != nil {
		t.Fatalf("UpsertResumption: %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	br, err := bridge.New(func(context.Context) (*endpoint.Topology, error) {
		return &endpoint.Topology{Version: versiontest.Profile()}, nil
	}, mdns.NewNoop(), bridge.Config{Version: versiontest.Profile()}, logger)
	if err != nil {
		t.Fatal(err)
	}
	gm, err := groups.NewManager(st, logger)
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{st: st, logger: logger, caseIDs: newCaseIdentities(logger, nil), br: br, groups: gm}

	n.fabricUpdated(ctx, idx)

	if _, err := st.GetResumptionByPeer(ctx, idx, 7); !errors.Is(err, store.ErrResumptionNotFound) {
		t.Errorf("resumption record after UpdateNOC: err = %v, want ErrResumptionNotFound", err)
	}
}
