// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

type g10Flow struct{}

func (g10Flow) MatterMeasurementClass() contract.MeasurementClass { return contract.MeasurementFlow }
func (g10Flow) MatterFloatValue(context.Context) (float64, bool)  { return 1, true }

// g10Singleton is a BasicInformation-id server: on the Aggregator it is a
// misplaced RootNode singleton, which refuses the assembly in every mode.
type g10Singleton struct{}

func (g10Singleton) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (g10Singleton) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (g10Singleton) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (g g10Singleton) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0x0028,
		Reportable: nil,
	}
}

func g10EndpointA(t *testing.T, topo *endpoint.Topology) *endpoint.Endpoint {
	t.Helper()
	for _, ep := range topo.Endpoints {
		if ep.SourceKey != nil && ep.SourceKey.String() == "a" {
			return ep
		}
	}
	t.Fatal("key a is not in the served topology")
	return nil
}

// TestRefusedReassemblyKeepsTheRegistry: the bridge refuses a topology
// after the host's Snapshotter assembled it, so the assembler's registry
// changes travel with the topology and are committed only where the bridge
// swaps it in. Snapshot 2 drops key "a" and is refused; "a" of the served
// topology keeps its state, and snapshot 3, which restores it, serves the
// same DataVersion — not a fresh state.
func TestRefusedReassemblyKeepsTheRegistry(t *testing.T) {
	t.Parallel()
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var withA atomic.Bool
	withA.Store(true)
	snap := func(ctx context.Context) (*endpoint.Topology, error) {
		var specs []endpoint.Spec
		if withA.Load() {
			specs = append(specs, endpoint.Spec{StableKey: endpoint.StringKey("a"), DeviceType: 0x0306, FriendlyName: "Flow", Measurement: g10Flow{}})
		}
		return asm.AssemblePending(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: specs}})
	}
	b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.Stop(ctx)
	})
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	const flowCluster = 0x0404
	before := g10EndpointA(t, b.Topology()).ClusterDataVersion(flowCluster)

	descriptor, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	withA.Store(false)
	if err := b.AttachAggregatorClusters([]contract.ClusterServer{descriptor, g10Singleton{}}); err != nil {
		t.Fatal(err)
	}
	var refusal *endpoint.DeviceTypeConformanceError
	if err := b.Reassemble(context.Background()); !errors.As(err, &refusal) {
		t.Fatalf("Reassemble with a misplaced singleton = %v, want a refusal", err)
	}

	withA.Store(true)
	if err := b.AttachAggregatorClusters([]contract.ClusterServer{descriptor}); err != nil {
		t.Fatal(err)
	}
	if err := b.Reassemble(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := g10EndpointA(t, b.Topology()).ClusterDataVersion(flowCluster); got != before {
		t.Errorf("DataVersion of a after the refused reassembly = %d, want %d: the refused topology released a's state", got, before)
	}
}
