// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"slices"
	"testing"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// TestReattachedDescriptorKeepsTheHostsProvider: after the host's
// PartsList override, a later AttachRootClusters /
// AttachAggregatorClusters without a second override hands the fresh
// Descriptor the host's provider — before, it got neither that nor the
// bridge's default and served its static list (review II,
// R2-C2-api-0601).
func TestReattachedDescriptorKeepsTheHostsProvider(t *testing.T) {
	t.Parallel()
	for _, ep := range []struct {
		name       string
		deviceType datatype.DeviceTypeID
		attach     func(*Bridge, []contract.ClusterServer)
		provide    func(*Bridge, func() []datatype.EndpointNumber) bool
	}{
		{"root", 0x0016, func(b *Bridge, s []contract.ClusterServer) { _ = b.AttachRootClusters(s) }, (*Bridge).AttachRootPartsListProvider},
		{"Aggregator", 0x000E, (*Bridge).AttachAggregatorClusters, (*Bridge).AttachAggregatorPartsListProvider},
	} {
		t.Run(ep.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, err := New(withBridgedEndpoint, mdns.NewNoop(), Config{Listen: "127.0.0.1:0"}, nil)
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
					d, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: ep.deviceType, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D}})
					if err != nil {
						t.Fatalf("NewDescriptor: %v", err)
					}
					return d
				}
				ep.attach(b, []contract.ClusterServer{descriptor()})
				if !ep.provide(b, func() []datatype.EndpointNumber { return []datatype.EndpointNumber{42} }) {
					t.Fatal("the host's provider was not installed")
				}
				fresh := descriptor()
				ep.attach(b, []contract.ClusterServer{fresh})
				v, ok := fresh.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
				if got, _ := v.([]datatype.EndpointNumber); !ok || !slices.Equal(got, []datatype.EndpointNumber{42}) {
					t.Errorf("re-attached Descriptor's PartsList = %v (ok %v), want the host's [42]", v, ok)
				}
			})
		})
	}
}
