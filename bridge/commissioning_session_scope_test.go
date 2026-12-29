// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"slices"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sessionSeeingServer serves cluster and records whether a command it
// runs finds a [contract.CommissioningSession] in its context.
type sessionSeeingServer struct {
	bareGeneralCommissioning
	cluster datatype.ClusterID
	saw     *bool
}

// MatterDescribe implements [contract.ClusterServer].
func (s sessionSeeingServer) MatterDescribe() contract.ClusterDescription {
	d := s.bareGeneralCommissioning.MatterDescribe()
	d.ID = s.cluster
	return d
}

func (s sessionSeeingServer) MatterInvoke(ctx context.Context, _ datatype.CommandID, _ any) (any, error) {
	*s.saw = contract.CommissioningSessionFromContext(ctx) != nil
	return nil, nil
}

// TestCommissioningSessionOnlyForTheRootsOperationalCredentials: the
// session's owner reaches a command of OperationalCredentials on endpoint 0
// alone — GeneralCommissioning on the root, and OperationalCredentials or
// any other cluster on another endpoint, run without it, so no other server
// can move the PASE session onto a fabric.
func TestCommissioningSessionOnlyForTheRootsOperationalCredentials(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var rootOpCreds, rootGC, otherOpCreds, otherCluster bool
	root := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 0}
	root.PublishClusterServers([]contract.ClusterServer{
		sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &rootOpCreds},
		sessionSeeingServer{cluster: generalCommissioningClusterID, saw: &rootGC},
	})
	d := endpointpkg.NewTopologyDispatcher(&endpointpkg.Topology{Version: versiontest.Profile(), Endpoints: []*endpointpkg.Endpoint{
		root,
		{Version: versiontest.Profile(), ID: 1, Source: answeringSource{srvs: []contract.ClusterServer{
			sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &otherOpCreds},
			sessionSeeingServer{cluster: 0x0006, saw: &otherCluster},
		}}},
	}})
	scoped := b.withCommissioningSession(d, 5)
	for _, p := range []struct {
		ep      datatype.EndpointNumber
		cluster datatype.ClusterID
	}{{0, opcredsdef.ClusterID}, {0, generalCommissioningClusterID}, {1, opcredsdef.ClusterID}, {1, 0x0006}} {
		scoped.Invoke(context.Background(), contract.InternalSubject(), im.ConcreteCommandPath{Endpoint: p.ep, Cluster: p.cluster, Command: 0}, nil)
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

// TestCommissioningSessionForAWildcardAddNOCOnTheRoot: a wildcard-endpoint
// command of OperationalCredentials gets the session where it resolves to
// endpoint 0 and nowhere else — the scope is the resolved concrete path —
// and its results keep the order and the authorizer's verdicts of one
// expansion. Another cluster's wildcard command runs without the session.
func TestCommissioningSessionForAWildcardAddNOCOnTheRoot(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	var rootOpCreds, otherOpCreds, deniedOpCreds, otherCluster bool
	root := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 0}
	root.PublishClusterServers([]contract.ClusterServer{
		sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &rootOpCreds},
	})
	d := endpointpkg.NewTopologyDispatcher(&endpointpkg.Topology{Version: versiontest.Profile(), Endpoints: []*endpointpkg.Endpoint{
		root,
		{Version: versiontest.Profile(), ID: 2, Source: answeringSource{srvs: []contract.ClusterServer{
			sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &otherOpCreds},
			sessionSeeingServer{cluster: 0x0006, saw: &otherCluster},
		}}},
		{Version: versiontest.Profile(), ID: 3, Source: answeringSource{srvs: []contract.ClusterServer{
			sessionSeeingServer{cluster: opcredsdef.ClusterID, saw: &deniedOpCreds},
		}}},
	}})
	scoped, ok := b.withCommissioningSession(d, 5).(im.AuthorizingInvoker)
	if !ok {
		t.Fatal("the scoped dispatcher is not an im.AuthorizingInvoker")
	}
	var asked []datatype.EndpointNumber
	authorize := func(ep datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.CommandID) contract.Status {
		asked = append(asked, ep)
		if ep == 3 {
			return contract.StatusUnsupportedAccess
		}
		return contract.StatusSuccess
	}
	wild := im.WildcardCommandPath{Cluster: opcredsdef.ClusterID, Command: opcredsdef.CmdAddNoc}
	results := scoped.InvokeAuthorized(context.Background(), contract.InternalSubject(), wild, nil, authorize)
	ran := make([]datatype.EndpointNumber, 0, len(results))
	for _, r := range results {
		ran = append(ran, r.Path.Endpoint)
	}
	if !slices.Equal(ran, []datatype.EndpointNumber{0, 2}) {
		t.Errorf("ran on %v, want [0 2]", ran)
	}
	if !slices.Equal(asked, []datatype.EndpointNumber{0, 2, 3}) {
		t.Errorf("authorizer asked for %v, want [0 2 3], once each in order", asked)
	}
	if !rootOpCreds {
		t.Error("the wildcard AddNOC ran on the root without the commissioning session")
	}
	if otherOpCreds || deniedOpCreds {
		t.Errorf("the commissioning session reached OperationalCredentials on endpoint 2 (%v) or the denied endpoint 3 (%v)", otherOpCreds, deniedOpCreds)
	}
	scoped.InvokeAuthorized(context.Background(), contract.InternalSubject(), im.WildcardCommandPath{Cluster: 0x0006}, nil, authorize)
	if otherCluster {
		t.Error("the commissioning session reached another cluster's wildcard command")
	}
}

// fabricsOperationalCredentials serves OperationalCredentials whose Fabrics
// attribute lists the given fabrics.
type fabricsOperationalCredentials struct {
	bareOperationalCredentials
	fabrics []datatype.FabricIndex
}

func (o fabricsOperationalCredentials) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	if attr != opcredsdef.AttrFabrics {
		return nil, false
	}
	out := make([]opcredsdef.FabricDescriptorStruct, 0, len(o.fabrics))
	for _, f := range o.fabrics {
		out = append(out, opcredsdef.FabricDescriptorStruct{RootPublicKey: make([]byte, 65), VendorId: 0xFFF1, FabricId: 1, NodeId: 2, FabricIndex: f})
	}
	return out, true
}

// TestAdoptFabricRefusesAFabricTheNodeDoesNotHold: the session moves onto a
// fabric the root's OperationalCredentials lists in its Fabrics attribute,
// and only onto such a fabric — an unknown index, 0 among them, is an error
// and leaves the session where it was; without a root
// OperationalCredentials no fabric is held.
func TestAdoptFabricRefusesAFabricTheNodeDoesNotHold(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	reg := &adoptingRegistry{}
	b.AttachSessionRegistry(reg)
	b.AttachSessionLookup(mustSessionLookup(t, noSession, paseIs5))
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
