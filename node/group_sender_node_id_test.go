// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package node_test

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// TestFabricUpdateMovesTheGroupSenderToTheNewNodeID: after an UpdateNOC
// whose NOC carries another node id (the fabric row rewritten, then the
// node's fabric-updated hook), a group sender made before it sends as the
// new node id. matter.js resolves the session's fabric, and with it the
// node id, through the fabric manager on every read
// (packages/protocol/src/session/GroupSession.ts:235-237, :251-253 at
// 2fc8945be).
func TestFabricUpdateMovesTheGroupSenderToTheNewNodeID(t *testing.T) {
	t.Parallel()
	ctx := parityCtx(t)
	site := tcpSite(t)
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("l:1"), Name: "l"})
	if err != nil {
		t.Fatal(err)
	}
	p := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{light}}})
	n := p.Device.Node()
	idx := oneFabric(t, p.Device).FabricIndex
	st := n.Store()
	if err := st.UpsertGroupKeySet(ctx, store.GroupKeySet{FabricIndex: idx, GroupKeySetID: 0x0042, EpochKey0: bytes.Repeat([]byte{0x5C}, 16), EpochStart0: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: idx, GroupID: 0x0101, GroupKeySetID: 0x0042}); err != nil {
		t.Fatal(err)
	}
	if err := n.Groups().Reload(ctx, idx); err != nil {
		t.Fatal(err)
	}
	s, err := n.Groups().Sender(ctx, idx, 0x0101)
	if err != nil {
		t.Fatal(err)
	}
	newID := s.NodeID() + 1
	if err := st.UpdateFabricNodeID(ctx, idx, newID); err != nil {
		t.Fatal(err)
	}
	gc := n.Root().Groupcast
	before := gc.MatterDataVersion()
	node.FabricUpdated(ctx, n, idx)
	if got := s.NodeID(); got != newID {
		t.Fatalf("group sender node id %#x after the update, want %#x", got, newID)
	}
	// No membership moved: the update reports nothing to Groupcast's
	// subscribers.
	if got := gc.MatterDataVersion(); got != before {
		t.Fatalf("Groupcast DataVersion %d after the update, want %d unchanged", got, before)
	}
}
