// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package node_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// Config.TimeSynchronization serves the features on the root over the
// wire: SetTimeZone answers SetTimeZoneResponse, SetTrustedTimeSource
// stores the source with the accessing fabric, a list beyond its
// capacity is refused, and the AttributeList carries the features'
// attributes (TimeSynchronizationCluster.cpp at 043d5633).
func TestTimeSynchronizationFeaturesOnTheWire(t *testing.T) {
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.TimeSynchronization = node.TimeSynchronizationFeatures{Features: tsdef.FeatureTimeZone | tsdef.FeatureTimeSyncClient}
		// The features are ahead of matter.js (core.TimeSynchronizationAhead).
		cfg.Surface.Extensions = surface.NewExtensions("BD-chip-TimeSynchronization-Features")
	}}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := func(id uint32) im.ConcreteCommandPath {
		return im.ConcreteCommandPath{Endpoint: 0, Cluster: tsdef.ClusterID, Command: datatype.CommandID(id)}
	}
	berlin := "Europe/Berlin"
	res, err := fabrictest.Invoke(ctx, pair, cmd(uint32(tsdef.CmdSetTimeZone)).Endpoint, spec.CustomRequest{Cluster: cmd(uint32(tsdef.CmdSetTimeZone)).Cluster, Command: cmd(uint32(tsdef.CmdSetTimeZone)).Command, Fields: tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{Offset: 3600, Name: &berlin}}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != contract.StatusSuccess || !res.HasFields || res.Command != tsdef.CmdSetTimeZoneResponse {
		t.Fatalf("SetTimeZone answered %+v, want SetTimeZoneResponse", res)
	}
	h := uint64(time.Hour / time.Microsecond)
	res, err = fabrictest.Invoke(ctx, pair, cmd(uint32(tsdef.CmdSetTimeZone)).Endpoint, spec.CustomRequest{Cluster: cmd(uint32(tsdef.CmdSetTimeZone)).Cluster, Command: cmd(uint32(tsdef.CmdSetTimeZone)).Command, Fields: tsdef.SetTimeZoneRequest{TimeZone: []tsdef.TimeZoneStruct{{}, {ValidAt: h}, {ValidAt: 2 * h}}}})
	// The field's "1 to 2" is relaxed for the server (script/clustergen
	// relaxed.go), which answers RESOURCE_EXHAUSTED as chip's handler does
	// (TimeSynchronizationCluster.cpp:621-634, :1164-1179 at 043d5633) and
	// TC-TIMESYNC-2.4 step 16 expects (TC_TIMESYNC_2_4.py:154-162).
	if res.Status != contract.StatusResourceExhausted {
		t.Fatalf("three time zones answered %+v %v, want ResourceExhausted", res, err)
	}
	res, err = fabrictest.Invoke(ctx, pair, cmd(uint32(tsdef.CmdSetTrustedTimeSource)).Endpoint, spec.CustomRequest{Cluster: cmd(uint32(tsdef.CmdSetTrustedTimeSource)).Cluster, Command: cmd(uint32(tsdef.CmdSetTrustedTimeSource)).Command, Fields: tsdef.SetTrustedTimeSourceRequest{
		TrustedTimeSource: spec.ValueOf(tsdef.FabricScopedTrustedTimeSourceStruct{NodeId: pair.Controller.Fabric().RootNodeID, Endpoint: 0}),
	}})
	if err != nil || res.Status != contract.StatusSuccess {
		t.Fatalf("SetTrustedTimeSource: %+v %v", res, err)
	}
	tts, ok := pair.Device.Node().Root().TimeSynchronization.TrustedTimeSource()
	if !ok || tts.FabricIndex != 1 || tts.NodeId != pair.Controller.Fabric().RootNodeID {
		t.Errorf("TrustedTimeSource %+v %v", tts, ok)
	}
	// The enum attributes go on the wire as their values: a named enum type
	// went out as null.
	for _, id := range []uint32{uint32(tsdef.AttrTimeZoneDatabase), uint32(tsdef.AttrTimeSource)} {
		v, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, tsdef.ClusterID, datatype.AttributeID(id)))
		if err != nil || v.Value.El.IsNull {
			t.Errorf("read 0x%04X: %+v %v, want a value", id, v.Value.El, err)
		}
	}
	for _, id := range []uint32{uint32(tsdef.AttrTimeZone), uint32(tsdef.AttrDstOffset), uint32(tsdef.AttrLocalTime), uint32(tsdef.AttrTrustedTimeSource)} {
		if _, err := fabrictest.Read(ctx, pair, im.ConcreteAttributePath{Endpoint: 0, Cluster: tsdef.ClusterID, Attribute: datatype.AttributeID(id)}); err != nil {
			t.Errorf("read 0x%04X: %v", id, err)
		}
	}
}
