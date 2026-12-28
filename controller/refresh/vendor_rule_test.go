// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/refresh"
	"thingfabric.dev/go-fabric/datatype"
)

// What a host brings for a product whose plug keeps its consumption in a
// cluster of the vendor's and does not report it: the vendor, the cluster's
// definition and a rule. The vendor is a test vendor.
const (
	plugVendor  datatype.VendorID    = 0xFFF1
	plugCluster datatype.ClusterID   = 0xFFF1FC21
	plugWatt    datatype.AttributeID = 0xFFF1000A
	plugVoltage datatype.AttributeID = 0xFFF10008
)

var plugDefinition = &spec.Cluster{ID: plugCluster, Name: "TestPlug", Revision: 1, Attributes: []spec.Attribute{
	{ID: plugVoltage, Name: "Voltage", Type: spec.Type{Name: "uint32", Kind: spec.KindUint, Bits: 32}},
	{ID: plugWatt, Name: "Watt", Type: spec.Type{Name: "uint32", Kind: spec.KindUint, Bits: 32}},
}}

func init() { spec.Register(plugDefinition) }

// plugRule reads the plug's values every minute, as long as its firmware has
// not got the standard cluster, which it does report. The selection is that
// of matterjs-server's checkPolledAttributes
// (packages/ws-controller/src/controller/CustomClusterPoller.ts:76-128 at
// 9df552b): the vendor, the cluster on any endpoint, no
// ElectricalPowerMeasurement on any, and the attributes the node has.
func plugRule() refresh.Rule {
	return refresh.Rule{Name: "test plug", Interval: time.Minute, First: 45 * time.Second, Select: func(n *client.Node) (paths []client.AttributePath) {
		info, _ := basicinformation.StateFrom(n.Endpoint(0).Cluster(basicinformation.ClusterID))
		if info.VendorId != plugVendor {
			return nil
		}
		for _, ep := range n.Endpoints() {
			if ep.Cluster(electricalpowermeasurement.ClusterID) != nil {
				return nil
			}
			for _, id := range []datatype.AttributeID{plugVoltage, plugWatt} {
				if _, ok := ep.Cluster(plugCluster).Value(id); ok {
					paths = append(paths, client.AttributeAt(ep.Number(), plugCluster, id))
				}
			}
		}
		return paths
	}}
}

// TestVendorRule: a host writes such a rule with the public API alone. The
// first two are the selection cases of matterjs-server's
// packages/ws-controller/test/CustomClusterPollerTest.ts at 9df552b.
func TestVendorRule(t *testing.T) {
	t.Parallel()
	plug := func(edit func(image)) image {
		im := image{0: {basicinformation.ClusterID: {basicinformation.AttrVendorId: uint64(plugVendor)}}, 1: {plugCluster: {plugWatt: 0}}}
		if edit != nil {
			edit(im)
		}
		return im
	}
	for _, c := range []struct {
		name string
		im   image
		want []client.AttributePath
	}{
		{"polls a registered Eve node", plug(nil), []client.AttributePath{client.AttributeAt(1, plugCluster, plugWatt)}},
		{"ignores a node that is not an Eve device", image{0: {basicinformation.ClusterID: {basicinformation.AttrVendorId: 1}}, 1: {6: {0: 1}}}, nil},
		{"another vendor's node with the cluster", plug(func(im image) { im[0][basicinformation.ClusterID][basicinformation.AttrVendorId] = 1 }), nil},
		{"the standard cluster on another endpoint", plug(func(im image) {
			im[2] = map[datatype.ClusterID]map[datatype.AttributeID]uint64{electricalpowermeasurement.ClusterID: {8: 0}}
		}), nil},
		{"every attribute it has, on each endpoint", plug(func(im image) {
			im[3] = map[datatype.ClusterID]map[datatype.AttributeID]uint64{plugCluster: {plugVoltage: 230, plugWatt: 1}}
		}), []client.AttributePath{client.AttributeAt(1, plugCluster, plugWatt), client.AttributeAt(3, plugCluster, plugVoltage), client.AttributeAt(3, plugCluster, plugWatt)}},
		{"a node without an image", image{}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := plugRule().Select(c.im.node(t)); !slices.Equal(got, c.want) {
				t.Errorf("selected %v, want %v", got, c.want)
			}
		})
	}
}

// image is a node's attributes by endpoint and cluster, each a number.
type image map[datatype.EndpointNumber]map[datatype.ClusterID]map[datatype.AttributeID]uint64

func (im image) node(t *testing.T) *client.Node {
	t.Helper()
	values := map[datatype.EndpointNumber]map[datatype.ClusterID]map[datatype.AttributeID]spec.Encodable{}
	for _, ep := range slices.Sorted(maps.Keys(im)) {
		values[ep] = map[datatype.ClusterID]map[datatype.AttributeID]spec.Encodable{}
		for id, attrs := range im[ep] {
			values[ep][id] = map[datatype.AttributeID]spec.Encodable{}
			for a, v := range attrs {
				values[ep][id][a] = number(v)
			}
		}
	}
	return loadNode(t, values)
}
