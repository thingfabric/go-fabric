// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTopologyBridgedWithoutAnAggregator: the Aggregator is a role, not
// endpoint 1, so a topology of the root and one device has that device as
// its bridged endpoint, as a topology of the root and two has both; a nil
// entry is skipped.
func TestTopologyBridgedWithoutAnAggregator(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		topo *Topology
		want []datatype.EndpointNumber
	}{
		{"root and one device", &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1}}}, []datatype.EndpointNumber{1}},
		{"root and two devices", &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1}, {Version: versiontest.Profile(), ID: 2}}}, []datatype.EndpointNumber{1, 2}},
		{"root, aggregator, device, part", &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true}, {Version: versiontest.Profile(), ID: 2}, {Version: versiontest.Profile(), ID: 3, Part: true}}}, []datatype.EndpointNumber{2}},
		{"root only", &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}}}, nil},
		{"a nil entry", &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, nil, {Version: versiontest.Profile(), ID: 4}}}, []datatype.EndpointNumber{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []datatype.EndpointNumber
			for _, ep := range tc.topo.Bridged() {
				got = append(got, ep.ID)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Bridged() = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Bridged() = %v, want %v", got, tc.want)
				}
			}
			_ = tc.topo.FindByID(9)
			_ = tc.topo.Aggregator()
		})
	}
}
