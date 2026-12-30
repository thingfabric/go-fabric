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
	"thingfabric.dev/go-fabric/schema"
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

// raisedServer is a host's server that raises every attribute it lists to
// Administer and refuses each to every request.
type raisedServer struct {
	everything
	asked *[]datatype.AttributeID
}

func (s raisedServer) MatterDescribe() contract.ClusterDescription {
	d := s.everything.MatterDescribe()
	d.ReadPrivilege = map[datatype.AttributeID]datatype.Privilege{}
	d.WritePrivilege = map[datatype.AttributeID]datatype.Privilege{}
	for _, a := range d.Attributes {
		d.ReadPrivilege[a], d.WritePrivilege[a] = datatype.PrivilegeAdminister, datatype.PrivilegeAdminister
	}
	d.InvokePrivilege = map[datatype.CommandID]datatype.Privilege{}
	for _, c := range d.AcceptedCommands {
		d.InvokePrivilege[c] = datatype.PrivilegeAdminister
	}
	d.ReadAccess = func(_ context.Context, a datatype.AttributeID) bool {
		*s.asked = append(*s.asked, a)
		return false
	}
	return d
}

// TestAForeignElementAnswersAsAnUnknownOne: what a host's server says of an
// element the node's version does not have — a raised privilege, a refused
// read — is not asked, so the requester learns the same as of an element
// nobody has. For an element that is served both count.
func TestAForeignElementAnswersAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	const unknown = 0x7777
	viewer := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}
	attributes, commands := 0, 0
	for _, p := range []*schema.VersionProfile{versiontest.Profile(), versiontest.NextProfile()} {
		for id, f := range foreignClusters(t, p) {
			if f.Cluster {
				continue
			}
			called, asked := 0, []datatype.AttributeID(nil)
			srv := raisedServer{everything{id: id, foreign: f, called: &called}, &asked}
			d := NewTopologyDispatcher(&Topology{Version: p, Endpoints: []*Endpoint{{Version: p}, {Version: p, ID: 2, Source: hostSource{srv}}}})
			d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeView, nil)}})
			ctx := contract.WithSubject(t.Context(), viewer)
			answers := func(a datatype.AttributeID) [4]any {
				path := concreteAttrPath(2, id, a)
				rd := im.HandleReadRequest(ctx, d, viewer, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{path}})
				if len(rd.Reports) != 1 || !rd.Reports[0].IsStatus {
					t.Fatalf("Matter %s, 0x%04X/0x%X: reports %+v, want one status", p.Line(), id, a, rd.Reports)
				}
				return [4]any{d.MinReadPrivilege(2, id, a), d.MinWritePrivilege(2, id, a), d.AttributePathStatus(ctx, viewer, path), rd.Reports[0].Status.Status}
			}
			want := answers(unknown)
			if want[3] != contract.StatusUnsupportedAttribute {
				t.Errorf("an unknown attribute answers %v", want[3])
			}
			for _, a := range f.Attributes {
				attributes++
				if got := answers(a); got != want {
					t.Errorf("Matter %s, 0x%04X/0x%X: %v, an unknown attribute %v", p.Line(), id, a, got, want)
				}
			}
			for _, c := range f.RequestCommands {
				commands++
				if got := d.MinInvokePrivilege(2, id, c); got != d.MinInvokePrivilege(2, id, unknown) {
					t.Errorf("Matter %s, 0x%04X, command 0x%X: needs %v", p.Line(), id, c, got)
				}
			}
			if len(asked) != 0 || called != 0 {
				t.Errorf("Matter %s, 0x%04X: ReadAccess asked for %v, the server used %d times", p.Line(), id, asked, called)
			}
			if got := d.MinReadPrivilege(2, id, vendorElement); got != datatype.PrivilegeAdminister {
				t.Errorf("0x%04X: a served attribute is read at %v, want what its server asks for", id, got)
			}
			if got := d.AttributePathStatus(ctx, viewer, concreteAttrPath(2, id, vendorElement)); got != contract.StatusUnsupportedAccess || len(asked) == 0 {
				t.Errorf("0x%04X: a served attribute its server refuses: %v, asked %v", id, got, asked)
			}
		}
	}
	if attributes == 0 || commands == 0 {
		t.Errorf("compared %d attributes and %d commands", attributes, commands)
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
