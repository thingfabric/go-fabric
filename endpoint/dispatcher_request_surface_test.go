// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// countingSource counts its materialisations: every [ClusterServers] of
// its endpoint asks it for its servers once, with a fresh server each time.
type countingSource struct {
	calls *atomic.Int32
}

func (s countingSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s countingSource) MatterClusterServers() []contract.ClusterServer {
	s.calls.Add(1)
	return []contract.ClusterServer{&listServer{list: []uint16{1}}}
}

// TestRequestMaterialisesEachEndpointOnce: a request dispatched through
// [TopologyDispatcher.ForRequest] materialises each endpoint's cluster
// servers once — the ACL verdict, the privilege lookup and the answer
// come from the same instances — and the next request materialises
// afresh, so no surface outlives its request. The endpoint is the same
// *Endpoint in every request.
func TestRequestMaterialisesEachEndpointOnce(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	ep := &Endpoint{Version: versiontest.Profile(), ID: 3, Source: countingSource{calls: &calls}}
	base := NewTopologyDispatcher(makeTopology(ep))
	base.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})
	subject := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1234, FabricFiltered: true}
	ctx := contract.WithSubject(context.Background(), subject)
	const cluster = datatype.ClusterID(0xFFF1FC01)
	req := im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{
		concreteAttrPath(3, cluster, 0),
		{Endpoint: 3, Cluster: cluster, HasEndpoint: true, HasCluster: true},
	}}

	first := base.ForRequest()
	rd := im.HandleReadRequest(ctx, first, subject, req)
	if len(rd.Reports) == 0 {
		t.Fatalf("no attribute reports: %+v", rd)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("one request materialised the endpoint %d times, want 1", got)
	}
	served := sourceServer(t, first.servers(ep))
	if again := sourceServer(t, first.servers(ep)); again != served {
		t.Error("a request view served another instance the second time")
	}

	second := base.ForRequest()
	im.HandleReadRequest(ctx, second, subject, req)
	if got := calls.Load(); got != 2 {
		t.Errorf("two requests materialised the endpoint %d times, want 2", got)
	}
	if sourceServer(t, second.servers(ep)) == served {
		t.Error("the second request served the first request's surface")
	}
	if second.topology != base.topology || second.topology.FindByID(3) != ep {
		t.Error("a request view serves another topology or endpoint")
	}

	// A view reads the base's access-control source live.
	base.SetACLLister(nil)
	if st := base.ForRequest().CheckACL(ctx, subject, 3, cluster, datatype.PrivilegeView); st == contract.StatusSuccess {
		t.Error("a view kept an ACL source the dispatcher dropped")
	}
	if v := base.ForRequest().ForRequest(); v.base != base {
		t.Error("a view of a view is not a view of the dispatcher")
	}
}

// sourceServer is the countingSource's server among servers.
func sourceServer(t *testing.T, servers []contract.ClusterServer) *listServer {
	t.Helper()
	for _, srv := range servers {
		if l, ok := srv.(*listServer); ok {
			return l
		}
	}
	t.Fatal("the source's server is not served")
	return nil
}

// TestBridgedServerOutlivesReassemblyAndRequests: the
// BridgedDeviceBasicInformation server is the key's, so every request
// view, every materialisation and every reassembly of the key serve the
// same server, and the state set on one endpoint of the key — Reachable,
// the ConfigurationVersion — is served by the next. The endpoint keeps its
// number.
func TestBridgedServerOutlivesReassemblyAndRequests(t *testing.T) {
	t.Parallel()
	a := c3Assembler(t)
	old := assembleInstance(t, a, nil)
	srv := old.bridgedInfo()
	if srv == nil {
		t.Fatal("no BridgedDeviceBasicInformation server")
	}
	if !old.SetReachable(context.Background(), false) {
		t.Fatal("SetReachable(false) reported no change")
	}
	if _, err := old.IncreaseConfigurationVersion(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := assembleInstance(t, a, nil)
	if next.ID != old.ID {
		t.Errorf("endpoint number moved: %d -> %d", old.ID, next.ID)
	}
	if next.bridgedInfo() != srv {
		t.Error("a reassembly of the key built another BridgedDeviceBasicInformation server")
	}
	d := NewTopologyDispatcher(makeTopology(next))
	for range 2 {
		found := false
		for _, s := range d.ForRequest().servers(next) {
			if s == srv {
				found = true
			}
		}
		if !found {
			t.Error("a request view does not serve the key's server")
		}
	}
	if srv.Reachable() || next.ConfigurationVersion() != 2 {
		t.Errorf("Reachable %v, ConfigurationVersion %d; want false, 2", srv.Reachable(), next.ConfigurationVersion())
	}
}
