// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestWildcardServesEachEndpointOnce: a wildcard path expands to every
// endpoint exactly once, root first and endpoint 1 second — also when
// endpoint 1 is not an aggregator (it was listed twice) and when the
// aggregator is not endpoint 1 (it was left out).
func TestWildcardServesEachEndpointOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		topo *Topology
		want []datatype.EndpointNumber
	}{
		{
			name: "endpoint 1 is not an aggregator",
			topo: &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1}, {Version: versiontest.Profile(), ID: 2}}},
			want: []datatype.EndpointNumber{0, 1, 2},
		},
		{
			name: "aggregator on endpoint 3",
			topo: &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1}, {Version: versiontest.Profile(), ID: 2}, {Version: versiontest.Profile(), ID: 3, Aggregator: true}}},
			want: []datatype.EndpointNumber{0, 1, 2, 3},
		},
		{
			name: "aggregator on endpoint 1",
			topo: &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 2}, {Version: versiontest.Profile(), ID: 1, Aggregator: true}}},
			want: []datatype.EndpointNumber{0, 1, 2},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []datatype.EndpointNumber
			for _, ep := range NewTopologyDispatcher(tc.topo).resolveEndpoints(im.ConcreteAttributePath{}) {
				got = append(got, ep.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("wildcard endpoints = %v, want %v", got, tc.want)
			}
		})
	}
}
