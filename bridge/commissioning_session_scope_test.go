// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
)

// sessionSeeingServer serves cluster and records whether a command it
// runs finds a [contract.CommissioningSession] in its context.
type sessionSeeingServer struct {
	bareGeneralCommissioning
	cluster datatype.ClusterID
	saw     *bool
}

func (s sessionSeeingServer) MatterClusterID() datatype.ClusterID { return s.cluster }

func (s sessionSeeingServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	*s.saw = contract.CommissioningSessionFromContext(ctx) != nil
	return nil, nil
}

// TestCommissioningSessionOnlyForTheRootsOperationalCredentials (review of
// PR A, R1): the session's owner reaches a command of OperationalCredentials
// on endpoint 0 alone — GeneralCommissioning on the root, and
// OperationalCredentials or any other cluster on another endpoint, run
// without it, so no other server can move the PASE session onto a fabric.
func TestCommissioningSessionOnlyForTheRootsOperationalCredentials(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var rootOpCreds, rootGC, otherOpCreds, otherCluster bool
	root := &endpointpkg.Endpoint{ID: 0}
	root.PublishClusterServers([]contract.ClusterServer{
		sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &rootOpCreds},
		sessionSeeingServer{cluster: generalCommissioningClusterID, saw: &rootGC},
	})
	d := endpointpkg.NewTopologyDispatcher(&endpointpkg.Topology{Endpoints: []*endpointpkg.Endpoint{
		root,
		{ID: 1, Source: answeringSource{srvs: []contract.ClusterServer{
			sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &otherOpCreds},
			sessionSeeingServer{cluster: 0x0006, saw: &otherCluster},
		}}},
	}})
	scoped := b.withCommissioningSession(d, 5)
	for _, p := range []struct {
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
	}{{0, opcredsdef.ClusterID}, {0, generalCommissioningClusterID}, {1, opcredsdef.ClusterID}, {1, 0x0006}} {
		scoped.Invoke(context.Background(), im.ConcreteCommandPath{Endpoint: p.ep, HasEndpoint: true, Cluster: p.cluster, Command: 0}, nil)
	}
	if !rootOpCreds {
		t.Error("the root's OperationalCredentials ran without the commissioning session")
	}
	if rootGC || otherOpCreds || otherCluster {
		t.Errorf("the commissioning session reached GeneralCommissioning on the root (%v), OperationalCredentials on endpoint 1 (%v), another cluster (%v)",
			rootGC, otherOpCreds, otherCluster)
	}
	if _, ok := scoped.(im.CommandPathChecker); !ok {
		t.Error("the scoped dispatcher lost the topology dispatcher's capabilities")
	}
}

// fabricsOperationalCredentials serves OperationalCredentials whose Fabrics
// attribute lists the given fabrics.
type fabricsOperationalCredentials struct {
	bareOperationalCredentials
	fabrics []datatype.FabricIndex
}

func (o fabricsOperationalCredentials) MatterRead(attr datatype.AttributeID) (any, bool) {
	if attr != opcredsdef.AttrFabrics {
		return nil, false
	}
	out := make([]opcredsdef.FabricDescriptorStruct, 0, len(o.fabrics))
	for _, f := range o.fabrics {
		out = append(out, opcredsdef.FabricDescriptorStruct{RootPublicKey: make([]byte, 65), VendorId: 0xFFF1, FabricId: 1, NodeId: 2, FabricIndex: f})
	}
	return out, true
}

// TestAdoptFabricRefusesAFabricTheNodeDoesNotHold (review of PR A, R1): the
// session moves onto a fabric the root's OperationalCredentials lists in
// its Fabrics attribute, and only onto such a fabric — an unknown index,
// 0 among them, is an error and leaves the session where it was; without
// a root OperationalCredentials no fabric is held.
func TestAdoptFabricRefusesAFabricTheNodeDoesNotHold(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	reg := &adoptingRegistry{}
	b.AttachSessionRegistry(reg)
	b.AttachSessionLookup(NewOperationalSessionLookup(nil).WithPASEResolver(func(id datatype.SessionID) (bool, bool) {
		return id == 5, true
	}))
	sess := commissioningSession{b: b, sessionID: 5}
	if err := sess.AdoptFabric(3); !errors.Is(err, errFabricNotHeld) {
		t.Fatalf("adopt without a root OperationalCredentials: %v, want errFabricNotHeld", err)
	}
	if err := b.AttachRootClusters([]contract.ClusterServer{fabricsOperationalCredentials{fabrics: []datatype.FabricIndex{1, 3}}}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []datatype.FabricIndex{0, 2, 4} {
		if err := sess.AdoptFabric(f); !errors.Is(err, errFabricNotHeld) {
			t.Errorf("adopt fabric %d: %v, want errFabricNotHeld", f, err)
		}
	}
	if len(reg.adopted) != 0 {
		t.Fatalf("adopted %v onto a fabric the node does not hold", reg.adopted)
	}
	if err := sess.AdoptFabric(3); err != nil {
		t.Fatalf("adopt fabric 3: %v", err)
	}
	if reg.adopted[5] != 3 {
		t.Fatalf("adopted %v, want PASE session 5 on fabric 3", reg.adopted)
	}
}
