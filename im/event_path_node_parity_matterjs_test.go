// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// An event path's node id is evaluated as an attribute path's is. Mirrors
// matter.js packages/protocol/src/action/server/EventReadResponse.ts at
// 2fc8945be: a concrete path naming another node answers UnsupportedNode
// before any access check (#addConcrete :159-162), a wildcard path naming
// another node selects nothing (#addWildcard :138-140); the node's id is
// its id on the session's fabric, UNSPECIFIED without one
// (DataResponse.ts:57-63). matter.js has no test case for it; this test
// states those lines.

const (
	evtLocalNode = datatype.NodeID(0x2222)
	evtOtherNode = datatype.NodeID(0x9999)
)

// TestEventPathsForNode: a path naming another node is dropped, a path
// naming this node loses its node, a path naming none is kept as it is.
func TestEventPathsForNode(t *testing.T) {
	t.Parallel()
	startUp := im.ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true}
	other := startUp
	other.Node, other.HasNode = evtOtherNode, true
	local := startUp
	local.Node, local.HasNode = evtLocalNode, true
	wildOther := im.ConcreteEventPath{Node: evtOtherNode, HasNode: true}

	got := im.EventPathsForNode([]im.ConcreteEventPath{other, local, wildOther, startUp}, evtLocalNode)
	want := []im.ConcreteEventPath{startUp, startUp}
	if len(got) != len(want) {
		t.Fatalf("paths %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("path %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestDeniedEventPathStatusesUnsupportedNode: a concrete path naming
// another node answers UNSUPPORTED_NODE ahead of the access check; one
// naming this node and a wildcard naming another answer nothing here.
// A local node id of 0 is compared as any other.
func TestDeniedEventPathStatusesUnsupportedNode(t *testing.T) {
	t.Parallel()
	startUp := im.ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true}
	other := startUp
	other.Node, other.HasNode = evtOtherNode, true
	local := startUp
	local.Node, local.HasNode = evtLocalNode, true
	wildOther := im.ConcreteEventPath{Node: evtOtherNode, HasNode: true}
	// A subject without any grant: the access check would deny every path.
	denyAll := im.EventReadAuthorizer{Version: versiontest.Profile(), Checker: denyingACL{}, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, LocalNodeID: evtLocalNode}}
	allowAll := im.EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModePASE, LocalNodeID: evtLocalNode}}
	ctx := context.Background()

	got := deniedStatuses(ctx, denyAll, []im.ConcreteEventPath{other})
	if len(got) != 1 || got[0].Status.Status != contract.StatusUnsupportedNode {
		t.Fatalf("concrete path naming another node, no access: %+v, want one UNSUPPORTED_NODE", got)
	}
	if got := deniedStatuses(ctx, allowAll, []im.ConcreteEventPath{other, local, wildOther}); len(got) != 1 || got[0].Status.Status != contract.StatusUnsupportedNode || got[0].Path != other {
		t.Fatalf("paths naming another node and this one: %+v, want one UNSUPPORTED_NODE for %+v", got, other)
	}
	// The subject always names this node's id; one that is 0 is compared
	// as any other.
	noLocal := allowAll
	noLocal.Subject.LocalNodeID = 0
	if got := deniedStatuses(context.Background(), noLocal, []im.ConcreteEventPath{other}); len(got) != 1 || got[0].Status.Status != contract.StatusUnsupportedNode {
		t.Fatalf("local node id 0: %+v, want one UNSUPPORTED_NODE", got)
	}
}

// deniedStatuses is the statuses half of [im.NewEventReports] without a log.
func deniedStatuses(ctx context.Context, auth im.EventReadAuthorizer, paths []im.ConcreteEventPath) []im.EventReport {
	statuses, _ := im.NewEventReports(ctx, auth, nil, paths, nil)
	return statuses
}

// denyingACL grants nothing.
type denyingACL struct{}

func (denyingACL) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusUnsupportedAccess
}
