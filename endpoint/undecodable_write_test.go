// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestUndecodableValueReachesNoServer: an im.UndecodableValue reaches no
// cluster server — a direct Write answers FAILURE on the path; through
// im the unicast interaction ends with FAILURE, the attribute data
// before it applied, and a group write ends with FAILURE too.
func TestUndecodableValueReachesNoServer(t *testing.T) {
	t.Parallel()
	bad := im.AttributeValue{Value: im.UndecodableValue{Err: errors.New("a structure to a scalar")}}
	newDispatcher := func() (*TopologyDispatcher, *appendScopeServer) {
		srv := &appendScopeServer{}
		d := NewTopologyDispatcher(makeTopology(&Endpoint{Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}))
		d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(2, datatype.PrivilegeAdminister, nil), groupEntry(2, datatype.PrivilegeOperate, nil, nil)}})
		return d, srv
	}
	path := concreteAttrPath(2, appendScopeCluster, appendScopeAttr)
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x2222})

	d, srv := newDispatcher()
	if res := d.Write(ctx, contract.SubjectOf(ctx), path, bad); len(res) != 1 || res[0].Status != contract.StatusFailure {
		t.Errorf("direct Write: %+v, want one FAILURE", res)
	}
	if len(srv.writes) != 0 {
		t.Errorf("the server received %+v", srv.writes)
	}

	d, srv = newDispatcher()
	good := im.AttributeValue{Value: []ownedEntry{{1, 2}}}
	wr := im.HandleWrite(ctx, d, contract.SubjectOf(ctx), im.WriteRequest{Writes: []im.AttributeWrite{{Path: path, Value: good}, {Path: path, Value: bad}}}).Response
	if wr.Status != contract.StatusFailure || len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusSuccess {
		t.Errorf("unicast: status %v responses %+v, want FAILURE after the first data's SUCCESS", wr.Status, wr.Responses)
	}
	if len(srv.writes) != 1 {
		t.Errorf("unicast: the server received %d writes, want the first only", len(srv.writes))
	}

	d, srv = newDispatcher()
	wild := path
	wild.HasEndpoint, wild.Endpoint = false, 0
	gctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: 2, Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2}}, FabricFiltered: true})
	out := im.HandleGroupWrite(gctx, d, contract.SubjectOf(gctx), im.WriteRequest{SuppressResponse: true, Writes: []im.AttributeWrite{{Path: wild, Value: bad}}})
	if out.Status != contract.StatusFailure || len(srv.writes) != 0 {
		t.Errorf("group: status %v, server writes %d — want FAILURE and none", out.Status, len(srv.writes))
	}
}
