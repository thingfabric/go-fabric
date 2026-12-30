// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// timedWildcardDispatcher serves every command on endpoints 2 and 3, grants
// every access check, and — when timedCmd is set — reports that one command
// as timed from its model ([TimedCommandProvider]). Only the timed gate of
// the wildcard expansion can keep a command from running on it.
type timedWildcardDispatcher struct {
	grantingDispatcher
	timedCmd *WildcardCommandPath
}

// Version implements [im.Dispatcher].
func (*timedWildcardDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *timedWildcardDispatcher) IsTimedCommand(_ datatype.EndpointNumber, cluster datatype.ClusterID, cmd datatype.CommandID) bool {
	return d.timedCmd != nil && d.timedCmd.Cluster == cluster && d.timedCmd.Command == cmd
}

func (d *timedWildcardDispatcher) CommandTargets(p WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber {
	var out []datatype.EndpointNumber
	for _, ep := range []datatype.EndpointNumber{2, 3} {
		if authorize(ep, p.Cluster, p.Command).IsSuccess() {
			out = append(out, ep)
		}
	}
	return out
}

// plainWildcardDispatcher is timedWildcardDispatcher without the
// TimedCommandProvider: the timed quality then comes from the schema.
type plainWildcardDispatcher struct {
	grantingDispatcher
}

// Version implements [im.Dispatcher].
func (*plainWildcardDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *plainWildcardDispatcher) CommandTargets(p WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber {
	var out []datatype.EndpointNumber
	for _, ep := range []datatype.EndpointNumber{2, 3} {
		if authorize(ep, p.Cluster, p.Command).IsSuccess() {
			out = append(out, ep)
		}
	}
	return out
}

// TestWildcardInvokeSkipsTimedCommandWithoutTimedRequest pins the timed
// check of a wildcard-endpoint invoke's expansion (invokeGate.wildcardTarget,
// matter.js #wildcardTargetOf in
// packages/protocol/src/action/server/CommandInvokeResponse.ts): a command
// with the timed quality, sent outside a timed interaction, runs on no
// endpoint and answers nothing — the endpoints are skipped, not reported —
// and the dispatch-endpoint set is empty. Inside a timed interaction it
// runs on every endpoint. Without the check a wildcard path would run a
// timed-only command (AdministratorCommissioning, DoorLock) untimed on
// every endpoint. The group path has its own authorizer and is covered in
// group_parity_matterjs_test.go.
func TestWildcardInvokeSkipsTimedCommandWithoutTimedRequest(t *testing.T) {
	t.Parallel()
	const (
		adminCommissioning      uint32 = 0x003C
		openCommissioningWindow uint32 = 0x00
		onOff                   uint32 = 0x0006
		toggle                  uint32 = 0x02
	)
	if !versiontest.Profile().IsTimedInvoke(datatype.ClusterID(adminCommissioning), datatype.CommandID(openCommissioningWindow)) {
		t.Fatal("precondition: AdministratorCommissioning.OpenCommissioningWindow is not timed in the schema")
	}
	type dispatcher interface {
		Dispatcher
		AuthorizingInvoker
		CommandTargeter
		ran() []ConcreteCommandPath
	}
	cases := []struct {
		name string
		cmd  CommandInvocation
		d    func() dispatcher
	}{
		{"timed in the schema", wildcardInvoke(datatype.ClusterID(adminCommissioning), datatype.CommandID(openCommissioningWindow)), func() dispatcher { return &plainWildcardDispatcher{} }},
		{"timed in the server's model", wildcardInvoke(datatype.ClusterID(onOff), datatype.CommandID(toggle)), func() dispatcher {
			return &timedWildcardDispatcher{timedCmd: &WildcardCommandPath{Cluster: datatype.ClusterID(onOff), Command: datatype.CommandID(toggle)}}
		}},
	}
	session := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})
	for _, tc := range cases {
		t.Run(tc.name+"/untimed", func(t *testing.T) {
			t.Parallel()
			ctx := contract.WithSubject(session, func() contract.Subject { s := contract.SubjectOf(session); s.Timed = false; return s }())
			d := tc.d()
			req := InvokeRequest{Invokes: []CommandInvocation{tc.cmd}}
			if got := DispatchEndpoints(ctx, d, contract.SubjectOf(ctx), req); len(got) != 0 {
				t.Errorf("DispatchEndpoints = %v, want none outside a timed interaction", got)
			}
			resp := HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), req)
			if len(resp.Responses) != 0 || len(d.ran()) != 0 {
				t.Errorf("answered %+v and ran on %v, want no entry and no endpoint", resp.Responses, d.ran())
			}
		})
		t.Run(tc.name+"/timed", func(t *testing.T) {
			t.Parallel()
			ctx := contract.WithSubject(session, func() contract.Subject { s := contract.SubjectOf(session); s.Timed = true; return s }())
			d := tc.d()
			req := InvokeRequest{Invokes: []CommandInvocation{tc.cmd}}
			if got := DispatchEndpoints(ctx, d, contract.SubjectOf(ctx), req); len(got) != 2 || !got[2] || !got[3] {
				t.Errorf("DispatchEndpoints = %v, want {2, 3}", got)
			}
			HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), req)
			var eps []datatype.EndpointNumber
			for _, p := range d.ran() {
				eps = append(eps, p.Endpoint)
			}
			if !slices.Equal(eps, []datatype.EndpointNumber{2, 3}) {
				t.Errorf("ran on %v, want [2 3]", eps)
			}
		})
	}
}

func (d *timedWildcardDispatcher) ran() []ConcreteCommandPath { return d.invoked }
func (d *plainWildcardDispatcher) ran() []ConcreteCommandPath { return d.invoked }
