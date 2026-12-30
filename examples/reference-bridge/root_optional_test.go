// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	ethdiagdef "thingfabric.dev/go-fabric/cluster/spec/ethernetnetworkdiagnostics"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	lcfgdef "thingfabric.dev/go-fabric/cluster/spec/localizationconfiguration"
	swdiagdef "thingfabric.dev/go-fabric/cluster/spec/softwarediagnostics"
	tfldef "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	unitdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
	userlabeldef "thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/node"
)

// TestRootMountsLabelsLocalizationAndDiagnostics: the root serves the seven
// optional clusters, and a UserLabel list a controller wrote survives a
// restart on the same database.
func TestRootMountsLabelsLocalizationAndDiagnostics(t *testing.T) {
	t.Parallel()
	servers, _ := testRootClusters(t)
	ids := make([]uint32, 0, len(servers))
	for _, s := range servers {
		ids = append(ids, uint32(s.MatterDescribe().ID))
	}
	for _, id := range []uint32{
		uint32(fixedlabeldef.ClusterID), uint32(userlabeldef.ClusterID), uint32(lcfgdef.ClusterID), uint32(tfldef.ClusterID),
		uint32(unitdef.ClusterID), uint32(swdiagdef.ClusterID), uint32(ethdiagdef.ClusterID),
	} {
		if !slices.Contains(ids, id) {
			t.Errorf("root does not serve cluster 0x%04X", id)
		}
	}

	// A UserLabel list written on one boot is served on the next: two
	// nodes, one after the other, over one database.
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	path := filepath.Join(t.TempDir(), "reference-bridge.db")
	userLabel := func(n *node.Node) contract.ClusterServer {
		t.Helper()
		for _, s := range n.Root().Servers() {
			if s.MatterDescribe().ID == userlabeldef.ClusterID {
				return s
			}
		}
		t.Fatal("no UserLabel")
		return nil
	}
	first := testNode(t, newFleet(at16), path)
	want := spec.List[userlabeldef.LabelStruct]{{Label: "room", Value: "office"}}
	if _, err := userLabel(first).MatterWrite(ctx, userlabeldef.AttrLabelList, want); err != nil {
		t.Fatal(err)
	}
	if err := first.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	second := testNode(t, newFleet(at16), path)
	if v, _ := userLabel(second).MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), userlabeldef.AttrLabelList); !slices.Equal(v.(spec.List[userlabeldef.LabelStruct]), want) {
		t.Errorf("after restart LabelList %v, want %v", v, want)
	}
}
