// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/schema"
)

// snapshotAt is a [Snapshotter] of a root and an Aggregator at version, with
// eps beside them.
func snapshotAt(version *schema.VersionProfile, eps ...*endpoint.Endpoint) Snapshotter {
	return func(context.Context) (*endpoint.Topology, error) {
		return &endpoint.Topology{Version: version, Endpoints: append([]*endpoint.Endpoint{
			{Version: version, ID: 0, DeviceType: 0x0016},
			{Version: version, ID: 1, Aggregator: true, DeviceType: 0x000E, HasParentEndpointID: true},
		}, eps...)}, nil
	}
}

// TestTopologyOfAnotherVersionIsRefused: a topology with an endpoint, a part
// among them, that has no Matter version or another than the bridge's starts
// no bridge and replaces no served topology; the error names the endpoint.
func TestTopologyOfAnotherVersionIsRefused(t *testing.T) {
	t.Parallel()
	own, preview := versiontest.Profile(), versiontest.Preview()
	device := &endpoint.Endpoint{Version: own, ID: 5, HasParentEndpointID: true, ParentEndpointID: 1}
	part := func(v *schema.VersionProfile) *endpoint.Endpoint {
		return &endpoint.Endpoint{Version: v, ID: 6, Part: true, HasParentEndpointID: true, ParentEndpointID: 5}
	}
	for name, tc := range map[string]struct {
		snap  Snapshotter
		names string
	}{
		"no version":               {snapshotAt(own, &endpoint.Endpoint{ID: 5, HasParentEndpointID: true, ParentEndpointID: 1}), "endpoint 5: schema: no Matter version"},
		"another version":          {snapshotAt(own, &endpoint.Endpoint{Version: preview, ID: 5, HasParentEndpointID: true, ParentEndpointID: 1}), "endpoint 5: schema: Matter 99.0, not 1.6"},
		"a part without one":       {snapshotAt(own, device, part(nil)), "endpoint 6: schema: no Matter version"},
		"a part at another":        {snapshotAt(own, device, part(preview)), "endpoint 6: schema: Matter 99.0, not 1.6"},
		"all at another, a node's": {snapshotAt(preview), "the topology: schema: Matter 99.0, not 1.6"},
		"a topology without one":   {snapshotAt(nil), "the topology: schema: no Matter version"},
	} {
		refused := func(t *testing.T, err error) {
			t.Helper()
			if !errors.Is(err, ErrEndpointVersion) || !strings.Contains(err.Error(), tc.names) {
				t.Errorf("got %v, want ErrEndpointVersion with %q", err, tc.names)
			}
		}
		t.Run(name+", Start", func(t *testing.T) {
			t.Parallel()
			b, err := New(tc.snap, mdns.NewNoop(), Config{Version: own, Listen: "127.0.0.1:0"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			skipRequiredPortCheck(b)
			refused(t, b.Start(t.Context()))
			if b.Topology() != nil {
				t.Error("the refused topology is installed")
			}
		})
		t.Run(name+", Reassemble", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				snap := snapshotAt(own, device)
				b := newStartedBridgeWithSnapshotter(t, func(ctx context.Context) (*endpoint.Topology, error) { return snap(ctx) })
				served := b.Topology()
				snap = tc.snap
				refused(t, b.Reassemble(t.Context()))
				if served == nil || b.Topology() != served {
					t.Error("the served topology did not stay")
				}
			})
		})
	}
}
