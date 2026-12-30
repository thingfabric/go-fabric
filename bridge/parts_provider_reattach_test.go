// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"testing"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// TestReattachedDescriptorServesTheLivePartsList: a later
// AttachRootClusters / AttachAggregatorClusters on a running bridge hands
// the fresh Descriptor the bridge's live PartsList, not
// its static list; the list has no host override.
func TestReattachedDescriptorServesTheLivePartsList(t *testing.T) {
	t.Parallel()
	for _, ep := range []struct {
		name       string
		deviceType datatype.DeviceTypeID
		attach     func(*Bridge, []contract.ClusterServer)
		want       []datatype.EndpointNumber
	}{
		{"root", 0x0016, func(b *Bridge, s []contract.ClusterServer) { _ = b.AttachRootClusters(s) }, []datatype.EndpointNumber{1, 2}},
		{"Aggregator", 0x000E, func(b *Bridge, s []contract.ClusterServer) { _ = b.AttachAggregatorClusters(s) }, []datatype.EndpointNumber{2}},
	} {
		t.Run(ep.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, err := New(withBridgedEndpoint, mdns.NewNoop(), Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				serveInMemory(t, b)
				skipRequiredPortCheck(b)
				if err := b.Start(context.Background()); err != nil {
					t.Fatalf("Start: %v", err)
				}
				t.Cleanup(func() { _ = b.Stop(context.Background()) })
				descriptor := func() *mattercore.Descriptor {
					d, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: ep.deviceType, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
					if err != nil {
						t.Fatalf("NewDescriptor: %v", err)
					}
					return d
				}
				ep.attach(b, []contract.ClusterServer{descriptor()})
				fresh := descriptor()
				ep.attach(b, []contract.ClusterServer{fresh})
				v, ok := fresh.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
				if got, _ := v.([]datatype.EndpointNumber); !ok || !slices.Equal(got, ep.want) {
					t.Errorf("re-attached Descriptor's PartsList = %v (ok %v), want the live %v", v, ok, ep.want)
				}
			})
		})
	}
}
