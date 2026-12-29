// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// answeringServer is a server of cluster id whose every command answers
// resp: a hand-written cluster/core server's shape as the dispatcher sees
// it.
type answeringServer struct {
	handFormServer
	resp any
}

func (s answeringServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return s.resp, nil
}

// TestResponseCheckReachesEveryServer: the response check runs in the
// dispatcher with the request gate, after the server ([responseHeld]), so
// it reaches the hand-written cluster/core servers as every other: an
// absent response of a command whose response has a mandatory field is
// FAILURE (matter.js ProtocolService.ts:617-618, :710-726 at 2fc8945be), the
// generated form of a response is judged, a handler's deliberate NoResponse
// is not, and — with no response writer set (a host's own dispatcher) — a
// hand-written response form is not judged; the bridge sets its writer.
func TestResponseCheckReachesEveryServer(t *testing.T) {
	for _, c := range []struct {
		name    string
		cluster datatype.ClusterID
		cmd     datatype.CommandID
		resp    any
		status  contract.Status
	}{
		{"GeneralCommissioning ArmFailSafe, no response", gencommdef.ClusterID, gencommdef.CmdArmFailSafe, nil, contract.StatusFailure},
		{"OperationalCredentials CertificateChainRequest, no response", opcredsdef.ClusterID, opcredsdef.CmdCertificateChainRequest, nil, contract.StatusFailure},
		{"Groups AddGroup, no response", groupsdef.ClusterID, groupsdef.CmdAddGroup, nil, contract.StatusFailure},
		{"Groups AddGroup, a nil generated response", groupsdef.ClusterID, groupsdef.CmdAddGroup, (*groupsdef.AddGroupResponse)(nil), contract.StatusFailure},
		{"Groups AddGroup, the generated response", groupsdef.ClusterID, groupsdef.CmdAddGroup, groupsdef.AddGroupResponse{GroupId: 1}, contract.StatusSuccess},
		{"GeneralCommissioning ArmFailSafe, the hand response (not judged)", gencommdef.ClusterID, gencommdef.CmdArmFailSafe, gencommdef.ArmFailSafeResponse{}, contract.StatusSuccess},
		{"Groups AddGroup, NoResponse", groupsdef.ClusterID, groupsdef.CmdAddGroup, im.NoResponse{}, contract.StatusSuccess},
		{"GeneralCommissioning CommissioningComplete, no response", gencommdef.ClusterID, gencommdef.CmdCommissioningComplete, nil, contract.StatusFailure},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := answeringServer{handFormServer{uint32(c.cluster)}, c.resp}
			d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
			path := im.ConcreteCommandPath{Endpoint: 2, Cluster: c.cluster, Command: c.cmd}
			// A request the gate passes on to the server.
			req := opcredsdef.CertificateChainRequestRequest{CertificateType: 1}
			if res := d.Invoke(caseCtx(false), contract.SubjectOf(caseCtx(false)), path, req); res.Status != c.status {
				t.Errorf("Invoke: %v, want %v", res.Status, c.status)
			}
			if res := d.InvokeAuthorized(caseCtx(false), contract.SubjectOf(caseCtx(false)), im.WildcardCommandPath{Cluster: c.cluster, Command: c.cmd}, req, nil); len(res) != 1 || res[0].Status != c.status {
				t.Errorf("InvokeAuthorized (wildcard, group): %+v, want one %v", res, c.status)
			}
			if err := responseHeld(context.Background(), spec.DefinitionsOf(versiontest.Profile()), srv, c.cmd, nil, c.resp, nil); specserver.StatusOf(err) != c.status {
				t.Errorf("responseHeld: %v", err)
			}
		})
	}
}
