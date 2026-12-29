// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	eth "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestChangesOmittedIsNotReported: a change of a changes-omitted attribute
// ("C") advances the version and is told to the change listeners, and is
// left out of the report listeners' broadcast; a plain attribute changed
// with it is reported. matter.js filters the suppressed names out before
// broadcastChanges
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:167-172 at
// 2fc8945be).
func TestChangesOmittedIsNotReported(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(eth.Definition(versiontest.Profile()), specserver.Selection{
		Features:   uint32(eth.FeaturePacketCounts),
		Attributes: []datatype.AttributeID{eth.AttrPhyRate},
		Commands:   []datatype.CommandID{eth.CmdResetCounts},
	}, specserver.Config{
		Initial:  map[datatype.AttributeID]any{eth.AttrPacketRxCount: uint64(0), eth.AttrPhyRate: nil},
		Handlers: map[datatype.CommandID]specserver.CommandHandler{eth.CmdResetCounts: func(context.Context, any) (any, error) { return nil, nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var changed, reported []datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
		mu.Lock()
		changed = append(changed, c.Attributes...)
		mu.Unlock()
	})
	srv.OnAttributeReport(func(_ context.Context, c contract.Change) {
		mu.Lock()
		reported = append(reported, c.Attributes...)
		mu.Unlock()
	})
	v0 := srv.MatterDataVersion()
	if err := srv.SetAttributes(context.Background(), specbase.Values{eth.AttrPacketRxCount: uint64(5), eth.AttrPhyRate: eth.PHYRateRate1G}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if d := srv.MatterDataVersion() - v0; d != 1 {
		t.Errorf("the version advanced %d times, want once", d)
	}
	if !slices.Contains(changed, eth.AttrPacketRxCount) || !slices.Contains(changed, eth.AttrPhyRate) {
		t.Errorf("the change listeners heard %v, want PacketRxCount and PHYRate", changed)
	}
	if slices.Contains(reported, eth.AttrPacketRxCount) || !slices.Contains(reported, eth.AttrPhyRate) {
		t.Errorf("the report listeners heard %v, want PHYRate alone", reported)
	}
}
