// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

func TestClusterSurfaceReadsAsTheDispatcher(t *testing.T) {
	g := ClusterSurface(versiontest.Profile(), &globalAttrServer{id: 0x0006})
	want := surface.Cluster{
		ID: 0x0006, Revision: 7, FeatureMap: 0x42,
		Attributes: []datatype.AttributeID{
			spec.AttrGeneratedCommandList, spec.AttrAcceptedCommandList,
			spec.AttrAttributeList, spec.AttrFeatureMap, spec.AttrClusterRevision,
		},
		Accepted: []datatype.CommandID{}, Generated: []datatype.CommandID{}, Events: []datatype.EventID{},
	}
	if !reflect.DeepEqual(g, want) {
		t.Fatalf("globals-only server:\n got %+v\nwant %+v", g, want)
	}
	s := dtServer{id: 0x0008, features: uint8(3), attrs: []datatype.AttributeID{0x4000, 0}, cmds: []datatype.CommandID{4, 0}, events: []datatype.EventID{2, 1}}
	c := ClusterSurface(versiontest.Profile(), s)
	if c.FeatureMap != 3 || !reflect.DeepEqual(c.Accepted, []datatype.CommandID{0, 4}) || !reflect.DeepEqual(c.Events, []datatype.EventID{1, 2}) ||
		!reflect.DeepEqual(c.Attributes, []datatype.AttributeID{0, 0x4000, 0xFFF8, 0xFFF9, 0xFFFB, 0xFFFC, 0xFFFD}) || c.Revision != 0 {
		t.Fatalf("listing server: %+v", c)
	}
	// A server whose AttributeList is no id list reads as none, as the
	// write gate reads it.
	if l := ClusterSurface(versiontest.Profile(), listedServer{s}); len(l.Attributes) != 0 {
		t.Fatalf("unreadable AttributeList: %v", l.Attributes)
	}
	for v, want := range map[any]uint32{uint32(5): 5, uint16(5): 5, uint8(5): 5, uint64(5): 5, 5: 5, -1: 0, "x": 0} {
		if got := uintOf(v); got != want {
			t.Errorf("uintOf(%#v) = %d, want %d", v, got, want)
		}
	}
}

func TestSurfaceEndpoint(t *testing.T) {
	desc := descriptorFor(t, nil, 0x0100, 0x0013)
	first := dtServer{id: 0x0006, attrs: []datatype.AttributeID{0}}
	shadow := dtServer{id: 0x0006, attrs: []datatype.AttributeID{0, 0x4000}}
	ep := SurfaceEndpoint(versiontest.Profile(), "light", []contract.ClusterServer{first, nil, desc, shadow, dtServer{id: 0x0003}})
	if ep.Key != "light" || ep.Number != 0 {
		t.Fatalf("endpoint %+v", ep)
	}
	if want := []surface.DeviceTypeRef{{ID: 0x0100, Revision: 1}, {ID: 0x0013, Revision: 1}}; !reflect.DeepEqual(ep.DeviceTypes, want) {
		t.Fatalf("device types %v", ep.DeviceTypes)
	}
	ids := make([]datatype.ClusterID, 0, len(ep.Clusters))
	for _, c := range ep.Clusters {
		ids = append(ids, c.ID)
	}
	if !reflect.DeepEqual(ids, []datatype.ClusterID{0x0003, 0x0006, 0x001D}) {
		t.Fatalf("clusters %v", ids)
	}
	if got := ep.Clusters[1].Attributes; len(got) != 6 {
		t.Fatalf("the first server of a cluster id answers, got %v", got)
	}
	if none := SurfaceEndpoint(versiontest.Profile(), "", []contract.ClusterServer{first}); none.DeviceTypes != nil {
		t.Fatalf("device types without a Descriptor: %v", none.DeviceTypes)
	}
	if RenderSourceKey(StringKey("k")) != "k" || RenderSourceKey(nil) != "" {
		t.Fatal("RenderSourceKey")
	}
}
