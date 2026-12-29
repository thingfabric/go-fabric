// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// servedEndpoint serves a LevelControl server on a bridged endpoint behind
// the dispatcher, so a test writes as a controller does and reads the
// DataVersion a controller is served: the endpoint's, which the dispatcher
// advances once for a write that changed a value and leaves for one that
// changed none (endpoint/dispatcher.go WriteAuthorized; asserted the same
// way in endpoint/dataversion_every_cluster_test.go
// TestRootWriteAdvancesTheEndpointHeldVersion).
type servedEndpoint struct {
	d  *endpoint.TopologyDispatcher
	ep *endpoint.Endpoint
}

// serve puts srv on bridged endpoint 2 beside the root and an Aggregator.
func serve(t *testing.T, srv contract.ClusterServer) servedEndpoint {
	t.Helper()
	ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 2, DeviceType: 0x0101}
	ep.PublishClusterServers([]contract.ClusterServer{srv})
	return servedEndpoint{
		d: endpoint.NewTopologyDispatcher(&endpoint.Topology{
			Version:   versiontest.Profile(),
			Endpoints: []*endpoint.Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, ep},
			VendorID:  0xFFF1, ProductID: 0x8000,
		}),
		ep: ep,
	}
}

// version is the endpoint's DataVersion of LevelControl.
func (e servedEndpoint) version() datatype.DataVersion {
	return e.ep.ClusterDataVersion(lvldef.ClusterID)
}

// write writes v (nil for null) to attr through the dispatcher as the node
// itself ([contract.InternalSubject]) and returns
// its verdict: whether the commit changed the attribute, or the status of
// a refused write as an error.
func (e servedEndpoint) write(ctx context.Context, attr datatype.AttributeID, v any) (changed bool, err error) {
	value := im.AttributeValue{Value: v, IsNull: v == nil}
	res := e.d.Write(ctx, contract.InternalSubject(), im.ConcreteAttributePath{
		Endpoint: e.ep.ID, Cluster: lvldef.ClusterID, Attribute: attr,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}, value)
	if len(res) != 1 {
		return false, fmt.Errorf("%d write results", len(res))
	}
	if res[0].Status != contract.StatusSuccess {
		return false, fmt.Errorf("write of 0x%04X: status %v", attr, res[0].Status)
	}
	return res[0].Commit != nil && len(res[0].Commit.Changed) > 0, nil
}

// changeReports counts the changes a server reports to its
// [levelcontrol.Server.OnAttributeChange] listeners — the server's own
// account of what moved, from which the bridge advances the endpoint's
// DataVersion.
type changeReports struct {
	mu sync.Mutex
	n  int
}

// countChanges subscribes to srv's change reports for the rest of the
// test.
func countChanges(t *testing.T, srv *levelcontrol.Server) *changeReports {
	t.Helper()
	c := &changeReports{}
	t.Cleanup(srv.OnAttributeChange(func(context.Context, contract.Change) {
		c.mu.Lock()
		c.n++
		c.mu.Unlock()
	}))
	return c
}

// count is the number of changes reported so far.
func (c *changeReports) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// currentLevel is CurrentLevel as srv serves it.
func currentLevel(srv *levelcontrol.Server) any {
	v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lvldef.AttrCurrentLevel)
	return v
}
