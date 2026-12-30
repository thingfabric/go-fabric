// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package im

// The Large Message gate of the invoke path: a command with the Large
// Message quality ("L") on a session that carries no large messages answers
// InvalidTransportType for its concrete path and is left out of a wildcard
// path's targets — matter.js
// packages/protocol/src/action/server/CommandInvokeResponse.ts:287-291 and
// :384-392 at 2fc8945be, connectedhomeip CheckCommandFlags
// (src/app/InteractionModelEngine.cpp:1886-1895 at 043d5633). No matter.js
// unit test of the server gate exists at the pin; the table is this
// module's.

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

const (
	lmProviderCluster datatype.ClusterID = 0x0553 // WebRtcTransportProvider
	lmProvideOffer    uint32             = 0x02   // ProvideOffer, "L"
	lmOnOffCluster    datatype.ClusterID = 0x0006
	lmToggle          uint32             = 0x02
)

// lmGateDispatcher grants or refuses each gate on demand: the access check
// (denyACL), the path's existence (pathStatus) and the command's timed
// quality from its model (timed). Wildcard paths expand to endpoints 2 and 3.
type lmGateDispatcher struct {
	grantingDispatcher
	denyACL    bool
	pathStatus contract.Status
	timed      bool
}

// Version implements [im.Dispatcher].
func (*lmGateDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *lmGateDispatcher) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	if d.denyACL {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

func (d *lmGateDispatcher) CommandPathStatus(ConcreteCommandPath) contract.Status {
	if d.pathStatus == 0 {
		return contract.StatusSuccess
	}
	return d.pathStatus
}

func (d *lmGateDispatcher) IsTimedCommand(datatype.EndpointNumber, datatype.ClusterID, datatype.CommandID) bool {
	return d.timed
}

func (d *lmGateDispatcher) CommandTargets(p WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber {
	var out []datatype.EndpointNumber
	for _, ep := range []datatype.EndpointNumber{2, 3} {
		if authorize(ep, p.Cluster, p.Command).IsSuccess() {
			out = append(out, ep)
		}
	}
	return out
}

func lmConcreteInvoke(cluster datatype.ClusterID, cmd datatype.CommandID) CommandInvocation {
	inv := wildcardInvoke(cluster, cmd)
	inv.Path = ConcreteCommandPath{Endpoint: 2, Cluster: cluster, Command: cmd}
	return inv
}

// TestInvokeLargeMessageGate is the gate table: a Large Message command over
// UDP, BLE (both stated as no large messages) and TCP, on a concrete and on
// a wildcard path; a command without the quality is never refused.
func TestInvokeLargeMessageGate(t *testing.T) {
	t.Parallel()
	if !versiontest.Profile().CommandLargeMessage(lmProviderCluster, datatype.CommandID(lmProvideOffer)) {
		t.Fatal("precondition: WebRtcTransportProvider.ProvideOffer has no Large Message quality in the schema")
	}
	if versiontest.Profile().CommandLargeMessage(lmOnOffCluster, datatype.CommandID(lmToggle)) {
		t.Fatal("precondition: OnOff.Toggle has the Large Message quality")
	}
	base := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})
	sessions := []struct {
		name  string
		ctx   context.Context
		large bool // the session carries large messages
	}{
		{"udp", contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.LargeMessage = false; return s }()), false},
		{"ble", contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.LargeMessage = false; return s }()), false},
		{"tcp", contract.WithSubject(base, func() contract.Subject { s := contract.SubjectOf(base); s.LargeMessage = true; return s }()), true},
	}
	for _, s := range sessions {
		t.Run(s.name+"/concrete", func(t *testing.T) {
			t.Parallel()
			d := &lmGateDispatcher{}
			resp := HandleInvokeRequest(s.ctx, d, contract.SubjectOf(s.ctx), InvokeRequest{Invokes: []CommandInvocation{lmConcreteInvoke(lmProviderCluster, datatype.CommandID(lmProvideOffer))}})
			if len(resp.Responses) != 1 {
				t.Fatalf("responses = %+v, want one", resp.Responses)
			}
			got := resp.Responses[0]
			if s.large {
				if len(d.invoked) != 1 {
					t.Errorf("the command did not run on a session that carries large messages: %+v", got)
				}
				return
			}
			if !got.IsStatus || got.Status.Status != contract.StatusInvalidTransportType || len(d.invoked) != 0 {
				t.Errorf("answered %+v, ran %v; want InvalidTransportType and nothing run", got, d.invoked)
			}
		})
		t.Run(s.name+"/wildcard", func(t *testing.T) {
			t.Parallel()
			d := &lmGateDispatcher{}
			req := InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(lmProviderCluster, datatype.CommandID(lmProvideOffer))}}
			eps := DispatchEndpoints(s.ctx, d, contract.SubjectOf(s.ctx), req)
			resp := HandleInvokeRequest(s.ctx, d, contract.SubjectOf(s.ctx), req)
			if s.large {
				if len(d.invoked) != 2 || len(eps) != 2 {
					t.Errorf("ran on %v (dispatch set %v), want endpoints 2 and 3", d.invoked, eps)
				}
				return
			}
			if len(resp.Responses) != 0 || len(d.invoked) != 0 || len(eps) != 0 {
				t.Errorf("answered %+v, ran %v, dispatch set %v; want the command left out silently", resp.Responses, d.invoked, eps)
			}
		})
		t.Run(s.name+"/plain command", func(t *testing.T) {
			t.Parallel()
			d := &lmGateDispatcher{}
			HandleInvokeRequest(s.ctx, d, contract.SubjectOf(s.ctx), InvokeRequest{Invokes: []CommandInvocation{lmConcreteInvoke(lmOnOffCluster, datatype.CommandID(lmToggle)), wildcardInvoke(lmOnOffCluster, datatype.CommandID(lmToggle))}})
			if len(d.invoked) != 3 {
				t.Errorf("a command without the quality ran on %v, want the concrete and both wildcard endpoints", d.invoked)
			}
		})
	}
}

// TestInvokeLargeMessageGateOrder pins where the gate sits among the other
// checks of a concrete path: after the existence check (UnsupportedCommand)
// and the command's privilege (UnsupportedAccess), before the timed quality
// (NeedsTimedInteraction) — CommandInvokeResponse.ts:269-301 at 2fc8945be.
// The fabric-scope check sits between the gate and the timed one there
// (:293-296); its place is not tested here: every session of this test has a
// fabric.
func TestInvokeLargeMessageGateOrder(t *testing.T) {
	t.Parallel()
	udp := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})
	cases := []struct {
		name string
		d    *lmGateDispatcher
		want contract.Status
	}{
		{"existence first", &lmGateDispatcher{pathStatus: contract.StatusUnsupportedCommand}, contract.StatusUnsupportedCommand},
		{"privilege first", &lmGateDispatcher{denyACL: true}, contract.StatusUnsupportedAccess},
		{"before timed", &lmGateDispatcher{timed: true}, contract.StatusInvalidTransportType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := HandleInvokeRequest(udp, tc.d, contract.SubjectOf(udp), InvokeRequest{Invokes: []CommandInvocation{lmConcreteInvoke(lmProviderCluster, datatype.CommandID(lmProvideOffer))}})
			if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != tc.want {
				t.Errorf("answered %+v, want %s", resp.Responses, tc.want)
			}
		})
	}
	// The wildcard path: a refused authority leaves the endpoint out before
	// the gate is asked, and so does the gate itself — no entry either way.
	d := &lmGateDispatcher{denyACL: true}
	if resp := HandleInvokeRequest(udp, d, contract.SubjectOf(udp), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(lmProviderCluster, datatype.CommandID(lmProvideOffer))}}); len(resp.Responses) != 0 {
		t.Errorf("wildcard with access refused answered %+v, want nothing", resp.Responses)
	}
}

// TestGroupInvokeLeavesALargeMessageCommandOut: a group session carries no
// large messages, so a group invoke of a Large Message command runs on no
// member endpoint, after the authority check; a command without the
// quality runs on every member (matter.js runs a group invoke through the
// wildcard expansion, CommandInvokeResponse.ts :142-166 at 2fc8945be, and
// #wildcardTargetOf leaves it out, :390-392).
func TestGroupInvokeLeavesALargeMessageCommandOut(t *testing.T) {
	t.Parallel()
	d := &lmGateDispatcher{}
	HandleGroupInvoke(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(lmProviderCluster, datatype.CommandID(lmProvideOffer))}}, nil)
	if len(d.invoked) != 0 {
		t.Fatalf("a Large Message command ran on %v over a group session", d.invoked)
	}
	HandleGroupInvoke(groupCtx(2, 3), d, contract.SubjectOf(groupCtx(2, 3)), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(lmOnOffCluster, datatype.CommandID(lmToggle))}}, nil)
	if len(d.invoked) != 2 {
		t.Fatalf("a plain command ran on %v, want both members", d.invoked)
	}
}
