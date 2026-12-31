// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jointfabric

import (
	"context"
	"testing"

	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// panickingSync is a host's port whose calls to a node panic while on.
type panickingSync struct {
	*trackingSync
	on bool
}

func (s *panickingSync) SyncACLs(ctx context.Context, node datatype.NodeID, entries []dsdef.DatastoreACLEntryStruct) error {
	if s.on {
		panic("the host's SyncACLs")
	}
	return s.trackingSync.SyncACLs(ctx, node, entries)
}

func (s *panickingSync) FetchEndpointList(ctx context.Context, node datatype.NodeID) ([]dsdef.DatastoreEndpointEntryStruct, error) {
	if s.on {
		panic("the host's FetchEndpointList")
	}
	return s.trackingSync.FetchEndpointList(ctx, node)
}

// TestAPanicOfThePortStaysInItsSync: a push and a refresh that a command
// started run on goroutines of the server's own. A panic of the host's port
// ends that push or refresh alone, and the node takes the next one.
func TestAPanicOfThePortStaysInItsSync(t *testing.T) {
	ctx := t.Context()
	port := &panickingSync{trackingSync: newTrackingSync(), on: true}
	d := newStore(t, port)
	mustOK(t, d.AddPendingNode(ctx, 1, "n"))
	for _, c := range []struct {
		cmd    datatype.CommandID
		fields any
	}{
		{dsdef.CmdAddAclToNode, dsdef.AddAclToNodeRequest{NodeId: 1, AclEntry: viewCASE}},
		{dsdef.CmdRefreshNode, dsdef.RefreshNodeRequest{NodeId: 1}},
	} {
		if st := invoke(t, d, c.cmd, c.fields); st != contract.StatusSuccess {
			t.Fatalf("command %#x: %v", c.cmd, st)
		}
		mustOK(t, d.Wait(ctx))
	}
	port.on = false
	if st := invoke(t, d, dsdef.CmdRefreshNode, dsdef.RefreshNodeRequest{NodeId: 1}); st != contract.StatusSuccess {
		t.Fatalf("the refresh after the panic: %v", st)
	}
	mustOK(t, d.Wait(ctx))
}
