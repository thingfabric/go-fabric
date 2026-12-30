// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestDispatcherRefusesAForeignEndpoint: a hand-built topology with an endpoint
// that has no Matter version or another than the topology's builds no
// dispatcher, so that no request finds it; the message names the endpoint.
func TestDispatcherRefusesAForeignEndpoint(t *testing.T) {
	t.Parallel()
	own := versiontest.Profile()
	for want, topo := range map[string]*Topology{
		"endpoint 2: schema: no Matter version":    {Version: own, Endpoints: []*Endpoint{{Version: own}, nil, {ID: 2}}},
		"endpoint 3: schema: Matter 99.0, not 1.6": {Version: own, Endpoints: []*Endpoint{{Version: own}, {ID: 3, Version: versiontest.Preview()}}},
		"": {Version: own, Endpoints: []*Endpoint{{Version: own}, nil}},
	} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if want == "" && msg != "" || !strings.Contains(msg, want) {
					t.Errorf("the panic is %q, want %q", msg, want)
				}
			}()
			NewTopologyDispatcher(topo)
		}()
	}
}
