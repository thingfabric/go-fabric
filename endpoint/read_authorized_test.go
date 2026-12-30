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

// countingServer counts its reads.
type countingServer struct{ reads atomic.Int32 }

func (s *countingServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	s.reads.Add(1)
	if attr <= 1 {
		return uint8(attr), true
	}
	return nil, false
}

func (*countingServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*countingServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *countingServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0xFFF1FC06,
		Attributes: []datatype.AttributeID{0, 1},
		Reportable: nil,
	}
}

// TestDeniedReadDoesNotReadTheServer: a subject without a grant drives no
// read of a server — the dispatcher authorises each resolved location
// before it reads there, for a concrete and a wildcard path alike; a
// granted subject reads.
func TestDeniedReadDoesNotReadTheServer(t *testing.T) {
	t.Parallel()
	srv := &countingServer{}
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{0x1111}, nil)}})
	denied := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x2222, FabricFiltered: true})
	granted := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
	paths := []im.ConcreteAttributePath{
		concreteAttrPath(2, 0xFFF1FC06, 0),
		{Endpoint: 2, Cluster: 0xFFF1FC06, HasEndpoint: true, HasCluster: true},
		{Cluster: 0xFFF1FC06, HasCluster: true},
	}
	rd := im.HandleReadRequest(denied, d, contract.SubjectOf(denied), im.ReadRequest{AttributeRequests: paths})
	if n := srv.reads.Load(); n != 0 {
		t.Errorf("a denied subject drove %d reads of the server", n)
	}
	if len(rd.Reports) != 1 || !rd.Reports[0].IsStatus || rd.Reports[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("denied: reports %+v, want one UnsupportedAccess (the concrete path)", rd.Reports)
	}
	rd = im.HandleReadRequest(granted, d, contract.SubjectOf(granted), im.ReadRequest{AttributeRequests: paths[:1]})
	if srv.reads.Load() == 0 || len(rd.Reports) != 1 || rd.Reports[0].IsStatus {
		t.Errorf("granted: reports %+v, server reads %d", rd.Reports, srv.reads.Load())
	}
}
