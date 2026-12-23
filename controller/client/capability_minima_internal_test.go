// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"testing"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/datatype"
)

// TestPathLimitsOfTheImage: a peer without the attribute, or without the two
// fields that came with revision 6 of the cluster, states no limit.
func TestPathLimitsOfTheImage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		minima []uint64 // nil: no attribute
		want   peer.PathLimits
	}{
		{"no attribute", nil, peer.PathLimits{}},
		{"an older revision", []uint64{3, 3}, peer.PathLimits{}},
		{"both", []uint64{3, 3, 1, 1, 12, 5}, peer.PathLimits{Read: 12, Subscribe: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n, _, _ := testNode(t, &MemoryStore{})
			if got := n.pathLimits(); got != (peer.PathLimits{}) {
				t.Fatalf("before the first image: %+v", got)
			}
			values := map[datatype.AttributeID]spec.Node{basicinformation.AttrSpecificationVersion: uintNode(0x0103_0000)}
			if tc.minima != nil {
				values[basicinformation.AttrCapabilityMinima] = structNode(tc.minima...)
			}
			b := &report{}
			b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID), uint32(basicinformation.ClusterID)})
			b.cluster(0, basicinformation.ClusterID, 0, values)
			n.apply(wildcard, &b.r, true)
			if got := n.pathLimits(); got != tc.want {
				t.Fatalf("%+v, want %+v", got, tc.want)
			}
		})
	}
}
