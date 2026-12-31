// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// eventServer states the access of its events 0 and 1.
type eventServer map[datatype.EventID]contract.EventAccess

func (eventServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) { return nil, false }

func (eventServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (eventServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (s eventServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: 0xFFF1FC31, Events: []datatype.EventID{0, 1}, EventAccess: s}
}

// TestEventAccessLevels: an event's read privilege is a requirement level or
// none is stated; anything else refuses the server.
func TestEventAccessLevels(t *testing.T) {
	t.Parallel()
	for privilege, ok := range map[datatype.Privilege]bool{0: true, datatype.PrivilegeManage: true, datatype.PrivilegeProxyView: false, 9: false} {
		srv := eventServer{1: {ReadPrivilege: privilege, FabricSensitive: true}}
		err := endpoint.CheckRequirementPrivileges([]contract.ClusterServer{srv})
		if ok != (err == nil) || (!ok && !errors.Is(err, endpoint.ErrPrivilegeNotRequirement)) {
			t.Errorf("privilege %d: %v", privilege, err)
		}
	}
}

// TestDispatcherEventAccess: a named event answers with its own entry, a
// path without an event with the lowest privilege among the served ones, and
// a path nothing serves with nothing.
func TestDispatcherEventAccess(t *testing.T) {
	t.Parallel()
	ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 5}
	ep.PublishClusterServers([]contract.ClusterServer{eventServer{
		0: {ReadPrivilege: datatype.PrivilegeAdminister},
		1: {ReadPrivilege: datatype.PrivilegeManage, FabricSensitive: true},
	}})
	d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{ep}})
	at := func(ep datatype.EndpointNumber, cluster datatype.ClusterID) im.ConcreteEventPath {
		return im.ConcreteEventPath{HasEndpoint: true, HasCluster: true, Endpoint: ep, Cluster: cluster}
	}
	named := at(5, 0xFFF1FC31)
	named.HasEvent = true
	if got := d.EventAccess(named); got != (contract.EventAccess{ReadPrivilege: datatype.PrivilegeAdminister}) {
		t.Errorf("event 0: %+v", got)
	}
	if got := d.EventAccess(at(5, 0xFFF1FC31)); got.ReadPrivilege != datatype.PrivilegeManage {
		t.Errorf("the cluster: %+v, want Manage", got)
	}
	for _, p := range []im.ConcreteEventPath{at(6, 0xFFF1FC31), at(5, 0xFFF1FC32)} {
		if got := d.EventAccess(p); got != (contract.EventAccess{}) {
			t.Errorf("%+v: %+v, want nothing", p, got)
		}
	}
}
