// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/mdns"
)

// privServer is a server of cluster id whose description requires read
// to read its attribute 0.
type privServer struct {
	id   datatype.ClusterID
	read datatype.Privilege
}

func (privServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (privServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (privServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (s privServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:            s.id,
		Attributes:    []datatype.AttributeID{0},
		ReadPrivilege: map[datatype.AttributeID]datatype.Privilege{0: s.read},
	}
}

// proxyViewServer requires ProxyView: no requirement level.
var proxyViewServer = privServer{id: 0xFFF1FC01, read: datatype.PrivilegeProxyView}

// serves reports whether endpoint ep of the bridge's topology serves
// cluster id.
func serves(b *bridge.Bridge, ep datatype.EndpointNumber, id datatype.ClusterID) bool {
	topo := b.Topology()
	if topo == nil {
		return false
	}
	for _, e := range topo.Endpoints {
		if e == nil || e.ID != ep {
			continue
		}
		for _, srv := range endpoint.ClusterServers(e) {
			if srv.MatterDescribe().ID == id {
				return true
			}
		}
	}
	return false
}

// TestHostServerSetsRefuseNonRequirementPrivilege: the server sets a host
// mounts past the assembler — the root's and the Aggregator's
// (node.Config.RootServers and AggregatorServers reach them) and the
// endpoints of a host snapshotter's own topology — are held to the
// requirement levels as the assembly holds a host surface:
// ErrPrivilegeNotRequirement, nothing attached, no topology installed.
func TestHostServerSetsRefuseNonRequirementPrivilege(t *testing.T) {
	t.Parallel()
	set := []contract.ClusterServer{proxyViewServer}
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
	t.Run("nothing attached", func(t *testing.T) {
		t.Parallel()
		r := newPortRig(t)
		const rootID, aggID datatype.ClusterID = 0xFFF1FC02, 0xFFF1FC03
		if err := r.b.AttachRootClusters([]contract.ClusterServer{privServer{id: rootID, read: datatype.PrivilegeView}}); err != nil {
			t.Fatal(err)
		}
		if err := r.b.AttachAggregatorClusters([]contract.ClusterServer{privServer{id: aggID, read: datatype.PrivilegeView}}); err != nil {
			t.Fatal(err)
		}
		if err := r.b.AttachRootClusters(set); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("AttachRootClusters = %v, want ErrPrivilegeNotRequirement", err)
		}
		if err := r.b.AttachAggregatorClusters(set); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("AttachAggregatorClusters = %v, want ErrPrivilegeNotRequirement", err)
		}
		if err := r.b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if !serves(r.b, 0, rootID) || !serves(r.b, 1, aggID) {
			t.Error("a refused attach replaced the sets attached before it")
		}
		if serves(r.b, 0, proxyViewServer.id) || serves(r.b, 1, proxyViewServer.id) {
			t.Error("a refused set is served")
		}
	})
	t.Run("Reassemble keeps the served topology", func(t *testing.T) {
		t.Parallel()
		var refuse atomic.Bool
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			topo, err := bridge.NewEmptySnapshotter()(ctx)
			if err != nil || !refuse.Load() {
				return topo, err
			}
			ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 5, DeviceType: 0x0100, Reachable: true}
			ep.PublishClusterServers(set)
			topo.Endpoints = append(topo.Endpoints, ep)
			return topo, nil
		}
		b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Stop(context.Background()) })
		if _, err := bridgetest.AttachRequiredPortsUnenforcedACL(b); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		before := b.Topology()
		if before == nil {
			t.Fatal("no topology after Start")
		}
		refuse.Store(true)
		if err := b.Reassemble(t.Context()); !errors.Is(err, endpoint.ErrPrivilegeNotRequirement) {
			t.Fatalf("Reassemble = %v, want ErrPrivilegeNotRequirement", err)
		}
		if b.Topology() != before {
			t.Fatal("a refused Reassemble replaced the served topology")
		}
	})
	t.Run("a snapshotter's own endpoint", func(t *testing.T) {
		t.Parallel()
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			topo, err := bridge.NewEmptySnapshotter()(ctx)
			if err != nil {
				return nil, err
			}
			ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 5, DeviceType: 0x0100, Reachable: true}
			ep.PublishClusterServers(set)
			topo.Endpoints = append(topo.Endpoints, ep)
			return topo, nil
		}
		b, err := bridge.New(snap, mdns.NewNoop(), bridge.Config{Version: versiontest.Profile(), Listen: "127.0.0.1:0"}, nil)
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
