// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// oneServer is a bridged endpoint's source holding one server.
type oneServer struct{ srv contract.ClusterServer }

func (o oneServer) MatterDeviceType() datatype.DeviceTypeID { return 0x0013 } // BridgedNode
func (o oneServer) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{o.srv}
}

// dispatched answers a controller's write of attrID and invoke of cmdID
// on srv through the endpoint dispatcher, the path a controller's request
// takes: the status is the one the dispatcher reads from the server's
// error by type (endpoint/dispatcher.go classifyError).
func dispatched(t *testing.T, srv contract.ClusterServer, attrID datatype.AttributeID, cmdID datatype.CommandID) (write, invoke contract.Status) {
	t.Helper()
	topo := &endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{
		{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, {Version: versiontest.Profile(), ID: 2, Source: oneServer{srv}},
	}}
	d := endpoint.NewTopologyDispatcher(topo)
	cluster := srv.MatterDescribe().ID
	// A fabric's request: the Groups and ScenesManagement commands are
	// fabric-scoped and are refused for no fabric before the command is.
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	results := d.Write(ctx, contract.SubjectOf(ctx), im.ConcreteAttributePath{
		Endpoint: 2, Cluster: cluster, Attribute: attrID,
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	}, im.AttributeValue{Value: uint8(1)})
	if len(results) != 1 {
		t.Fatalf("cluster 0x%04X: %d write results", cluster, len(results))
	}
	r := d.Invoke(ctx, contract.SubjectOf(ctx), im.ConcreteCommandPath{Endpoint: 2, Cluster: cluster, Command: cmdID}, nil)
	return results[0].Status, r.Status
}

// TestRefusalsAnswerTheirStatus: the servers whose refusal once read as
// "read-only" or "unknown command" text answer a write of a read-only
// attribute with UNSUPPORTED_WRITE and an unknown command with
// UNSUPPORTED_COMMAND, not FAILURE.
func TestRefusalsAnswerTheirStatus(t *testing.T) {
	t.Parallel()
	icd, err := core.NewICDManagement(core.ICDManagementConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	scenes, err := core.NewScenesManagement(core.ScenesConfig{Version: versiontest.Profile(), State: mustNew(core.NewScenesState(core.ScenesStateConfig{Version: versiontest.Profile()}))})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		srv    contract.ClusterServer
		attrID datatype.AttributeID
	}{
		{"ICDManagement", icd, 0x0000},
		{"NetworkCommissioning", mustNew(core.NewNetworkCommissioning(core.NetworkCommissioningConfig{Version: versiontest.Profile()})), 0x0000},
		{"Groups", newGroupsFixture(t, 4).ep3, 0x0000},
		{"ScenesManagement", scenes, 0x0001},
		{"GeneralDiagnostics", mustNew(core.NewGeneralDiagnostics(core.GeneralDiagnosticsConfig{Version: versiontest.Profile(), BootReason: 0})), 0x0000},
	} {
		write, invoke := dispatched(t, tc.srv, tc.attrID, 0xFE)
		if write != contract.StatusUnsupportedWrite {
			t.Errorf("%s: write of a read-only attribute answers %v, want UNSUPPORTED_WRITE", tc.name, write)
		}
		if invoke != contract.StatusUnsupportedCommand {
			t.Errorf("%s: an unknown command answers %v, want UNSUPPORTED_COMMAND", tc.name, invoke)
		}
	}
	// DiagnosticLogs serves no attribute of its own: a write of one it does
	// not serve is UNSUPPORTED_ATTRIBUTE, as the definition judges it.
	write, invoke := dispatched(t, mustNew(core.NewDiagnosticLogs(core.DiagnosticLogsConfig{Version: versiontest.Profile()})), 0x0000, 0xFE)
	if write != contract.StatusUnsupportedAttribute || invoke != contract.StatusUnsupportedCommand {
		t.Errorf("DiagnosticLogs: write %v, invoke %v; want UNSUPPORTED_ATTRIBUTE, UNSUPPORTED_COMMAND", write, invoke)
	}
}
