// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/mdns"
)

// proxyViewServer is a server whose description requires ProxyView to
// read its attribute 0: no requirement level.
type proxyViewServer struct{}

func (proxyViewServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (proxyViewServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (proxyViewServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (proxyViewServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:            0xFFF1FC01,
		Attributes:    []datatype.AttributeID{0},
		ReadPrivilege: map[datatype.AttributeID]datatype.Privilege{0: datatype.PrivilegeProxyView},
	}
}

// TestHostServerSetsRefuseNonRequirementPrivilege (F-db91886c-15): the
// server sets a host mounts past the assembler — the root's and the
// Aggregator's (node.Config.RootServers and AggregatorServers reach them)
// and the endpoints of a host snapshotter's own topology — are held to
// the requirement levels as the assembly holds a host surface:
// ErrPrivilegeNotRequirement, nothing attached, no topology installed.
func TestHostServerSetsRefuseNonRequirementPrivilege(t *testing.T) {
	t.Parallel()
	set := []contract.ClusterServer{proxyViewServer{}}
	t.Run("AttachRootClusters", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		if err := r.b.AttachRootClusters(set); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("AttachRootClusters = %v, want ErrPrivilegeNotRequirement", err)
		}
	})
	t.Run("AttachAggregatorClusters", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		if err := r.b.AttachAggregatorClusters(set); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("AttachAggregatorClusters = %v, want ErrPrivilegeNotRequirement", err)
		}
	})
	t.Run("a snapshotter's own endpoint", func(t *testing.T) {
		t.Parallel()
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			topo, err := bridge.NewEmptySnapshotter()(ctx)
			if err != nil {
				return nil, err
			}
			ep := &endpoint.Endpoint{ID: 5, DeviceType: 0x0100, Reachable: true}
			ep.PublishClusterServers(set)
			topo.Endpoints = append(topo.Endpoints, ep)
			return topo, nil
		}
		b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(t.Context()); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("Start = %v, want ErrPrivilegeNotRequirement", err)
		}
		if b.Topology() != nil {
			t.Fatal("a refused topology was installed")
		}
	})
}
