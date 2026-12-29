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

// fencedServer serves attributes 0 and 1 and admits a request's read of
// attribute 1 only from fabric 1; it counts its reads.
type fencedServer struct{ reads atomic.Int32 }

func (s *fencedServer) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	s.reads.Add(1)
	if attr <= 1 {
		return uint8(attr + 10), true
	}
	return nil, false
}

func (*fencedServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*fencedServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (*fencedServer) readAllowed(ctx context.Context, attr datatype.AttributeID) bool {
	fabric := contract.SubjectOf(ctx).Fabric
	return attr != 1 || fabric == 1
}

// MatterDescribe implements [contract.ClusterServer].
func (s *fencedServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         0xFFF1FC05,
		Attributes: []datatype.AttributeID{0, 1},
		Reportable: nil,
		ReadAccess: s.readAllowed,
	}
}

// TestReadAccessDeclarerIsAskedBeforeTheRead: the dispatcher asks a
// contract.ClusterDescription before the server's read; a refused
// concrete path is answered UNSUPPORTED_ACCESS, a refused attribute under
// a wildcard is left out without a status, and the server's read is not
// called for it. A local read is not asked.
func TestReadAccessDeclarerIsAskedBeforeTheRead(t *testing.T) {
	t.Parallel()
	srv := &fencedServer{}
	d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}))
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(2, datatype.PrivilegeAdminister, nil), caseEntry(1, datatype.PrivilegeAdminister, nil)}})
	fabric2 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x2222, FabricFiltered: true})
	fabric1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
	concrete := concreteAttrPath(2, 0xFFF1FC05, 1)

	res := d.Read(fabric2, contract.SubjectOf(fabric2), concrete)
	if len(res) != 1 || res[0].Status != contract.StatusUnsupportedAccess || srv.reads.Load() != 0 {
		t.Fatalf("concrete refused read: %+v, server reads %d — want one UnsupportedAccess, no read", res, srv.reads.Load())
	}
	if st := d.AttributePathStatus(fabric2, contract.SubjectOf(fabric2), concrete); st != contract.StatusUnsupportedAccess {
		t.Errorf("AttributePathStatus = %v, want UnsupportedAccess", st)
	}
	// Through the IM read: the status reaches the wire as the path's.
	rd := im.HandleReadRequest(fabric2, d, contract.SubjectOf(fabric2), im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{concrete}})
	if len(rd.Reports) != 1 || !rd.Reports[0].IsStatus || rd.Reports[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("IM read reports %+v, want one UnsupportedAccess status", rd.Reports)
	}
	// Wildcards: attribute 1 left out, attribute 0 (and the globals) read.
	for _, wild := range []im.ConcreteAttributePath{
		{Endpoint: 2, Cluster: 0xFFF1FC05, HasEndpoint: true, HasCluster: true},
		{Cluster: 0xFFF1FC05, Attribute: 1, HasCluster: true, HasAttribute: true},
	} {
		for _, r := range d.Read(fabric2, contract.SubjectOf(fabric2), wild) {
			if r.Path.Attribute == 1 {
				t.Errorf("wildcard %+v: attribute 1 reported %+v", wild, r)
			}
		}
	}
	if got := d.Read(fabric2, contract.SubjectOf(fabric2), concreteAttrPath(2, 0xFFF1FC05, 0)); len(got) != 1 || got[0].Status != contract.StatusSuccess {
		t.Errorf("an admitted attribute: %+v", got)
	}
	if got := d.Read(fabric1, contract.SubjectOf(fabric1), concrete); len(got) != 1 || got[0].Status != contract.StatusSuccess {
		t.Errorf("the admitted fabric: %+v", got)
	}
	if got := d.Read(context.Background(), contract.InternalSubject(), concrete); len(got) != 1 || got[0].Status != contract.StatusSuccess {
		t.Errorf("a local read: %+v", got)
	}
}
