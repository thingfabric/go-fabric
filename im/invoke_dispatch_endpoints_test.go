// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// gateDispatcher serves OnOff (0x0006) on endpoints 1 and 2, the second
// denied to the subject; Groups.AddGroup (0x0004/0x00) needs Manage, the
// subject holds Operate.
type gateDispatcher struct {
	testCapabilities
	invoked []uint16
}

// Version implements [im.Dispatcher].
func (*gateDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (*gateDispatcher) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return nil
}

func (*gateDispatcher) Write(context.Context, contract.Subject, ConcreteAttributePath, AttributeValue) []WriteResult {
	return nil
}

func (d *gateDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	d.invoked = append(d.invoked, uint16(p.Endpoint))
	return InvokeResult{Path: p, Status: contract.StatusSuccess}
}

func (*gateDispatcher) CommandPathStatus(p ConcreteCommandPath) contract.Status {
	if p.Cluster == 0x0006 && (p.Endpoint == 1 || p.Endpoint == 2) {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedCluster
}

func (*gateDispatcher) CheckACL(_ context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, _ datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	if endpoint == 2 || privilege > 3 {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

func (*gateDispatcher) MinInvokePrivilege(_ datatype.EndpointNumber, cluster datatype.ClusterID, _ datatype.CommandID) datatype.Privilege {
	if cluster == 0x0004 {
		return 4
	}
	return 3
}

func (d *gateDispatcher) targets(p WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber {
	var out []datatype.EndpointNumber
	for _, ep := range []datatype.EndpointNumber{1, 2} {
		if p.Cluster == 0x0006 && authorize(ep, p.Cluster, p.Command).IsSuccess() {
			out = append(out, ep)
		}
	}
	return out
}

func (d *gateDispatcher) CommandTargets(p WildcardCommandPath, authorize CommandAuthorizer) []datatype.EndpointNumber {
	return d.targets(p, authorize)
}

func (d *gateDispatcher) InvokeAuthorized(ctx context.Context, subject contract.Subject, p WildcardCommandPath, fields any, authorize CommandAuthorizer) []InvokeResult {
	targets := d.targets(p, authorize)
	out := make([]InvokeResult, 0, len(targets))
	for _, ep := range targets {
		at := p.At(ep)
		out = append(out, d.Invoke(ctx, subject, at, fields))
	}
	return out
}

func (*gateDispatcher) EventPathStatus(p ConcreteEventPath) contract.Status {
	if p.Endpoint != 0 {
		return contract.StatusUnsupportedEndpoint
	}
	return contract.StatusSuccess
}

// TestDispatchEndpoints: the endpoints an invoke will run on are the one of
// a concrete path that passes its checks and the targets of a wildcard, none
// for a refused path; and the wildcard invoke runs on the targets only.
// Mirrors three cases of matter.js
// packages/node/test/node/CommandInvokeResponseTest.ts:667-790 at 2fc8945be
// ("names the endpoint of a concrete path", "names every endpoint a wildcard
// path expands to", "leaves out a concrete path that fails validation"). Its
// cases for a missing timed interaction and for a fabric-scoped command on a
// session without a fabric are not here.
func TestDispatchEndpoints(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x55})
	d := &gateDispatcher{}
	cmd := func(ep datatype.EndpointNumber, has bool, cluster datatype.ClusterID, command datatype.CommandID) CommandInvocation {
		if !has {
			return CommandInvocation{Path: WildcardCommandPath{Cluster: cluster, Command: command}}
		}
		return CommandInvocation{Path: ConcreteCommandPath{Endpoint: ep, Cluster: cluster, Command: command}}
	}
	got := DispatchEndpoints(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{
		cmd(1, true, 0x0006, 1),  // dispatched
		cmd(0, true, 0x0006, 1),  // no OnOff on 0
		cmd(1, true, 0x0004, 0),  // Manage needed
		cmd(0, false, 0x0006, 1), // wildcard: 1 (2 denied)
	}})
	if len(got) != 1 || !got[1] {
		t.Fatalf("dispatch endpoints %v, want {1}", got)
	}
	resp := HandleInvokeRequest(ctx, d, contract.SubjectOf(ctx), InvokeRequest{Invokes: []CommandInvocation{cmd(0, false, 0x0006, 1)}})
	if len(resp.Responses) != 1 || resp.Responses[0].Path.Endpoint != 1 || len(d.invoked) != 1 {
		t.Fatalf("wildcard invoke %+v, invoked %v", resp.Responses, d.invoked)
	}
	// A cluster status goes out under FAILURE.
	ent := resultEntry(cmd(1, true, 0x0006, 1), InvokeResult{Status: contract.StatusConstraintError, ClusterStatus: 0x42, HasClusterStatus: true})
	if ent.Status.Status != contract.StatusFailure || ent.Status.ClusterStatus != 0x42 {
		t.Fatalf("entry %+v", ent)
	}
}

// TestDeniedEventPathStatusesExistence: a concrete event path that does not
// exist answers its existence status (EventReadResponse.ts:158-224 at
// 2fc8945be); a wildcard is skipped. The event scope of Messages 0x00 is
// fabric-sensitive, and AccountLogin 0x00 reads at Administer.
func TestDeniedEventPathStatusesExistence(t *testing.T) {
	t.Parallel()
	d := &gateDispatcher{}
	auth := EventReadAuthorizer{Version: versiontest.Profile(), Checker: d, Paths: d, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x55}}
	got := deniedEventPathStatuses(context.Background(), auth, []ConcreteEventPath{
		{Endpoint: 3, Cluster: 0x0028, Event: 0, HasEndpoint: true, HasCluster: true, HasEvent: true},
		{Endpoint: 0, Cluster: 0x0028, Event: 0, HasEndpoint: true, HasCluster: true, HasEvent: true},
		{Cluster: 0x0028, HasCluster: true},
	})
	if len(got) != 1 || got[0].Status.Status != contract.StatusUnsupportedEndpoint || got[0].Path.Endpoint != 3 {
		t.Fatalf("statuses %+v", got)
	}
	if !eventScope(versiontest.Profile(), 0x0097, 0x00, contract.EventAccess{}).Sensitive || eventScope(versiontest.Profile(), 0x050E, 0x00, contract.EventAccess{}).ReadPrivilege != 5 {
		t.Fatal("Messages not fabric-sensitive, or AccountLogin not read at Administer")
	}
}

// levelChecker grants every privilege up to level on every cluster.
type levelChecker struct{ level datatype.Privilege }

func (c levelChecker) CheckACL(_ context.Context, _ contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	if privilege <= c.level {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

// TestEventPathVerdictUsesTheEventPrivilege: a concrete event path is
// denied at its event's read privilege, not at the lowest of its cluster's
// (EventReadResponse.ts:220-225 at 2fc8945be, the event's readLevel), the
// level AuthorizeEventReports holds the event's records to.
func TestEventPathVerdictUsesTheEventPrivilege(t *testing.T) {
	t.Parallel()
	path := ConcreteEventPath{Endpoint: 1, Cluster: 0xFFF1FC00, Event: 1, HasEndpoint: true, HasCluster: true, HasEvent: true}
	for _, tc := range []struct {
		holds, needs datatype.Privilege
		want         contract.Status
	}{
		{datatype.PrivilegeOperate, datatype.PrivilegeView, contract.StatusSuccess},
		{datatype.PrivilegeOperate, datatype.PrivilegeManage, contract.StatusUnsupportedAccess},
		{datatype.PrivilegeManage, datatype.PrivilegeManage, contract.StatusSuccess},
	} {
		auth := EventReadAuthorizer{Version: versiontest.Profile(), Checker: levelChecker{tc.holds}, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x55}}
		if got := eventPathVerdict(context.Background(), auth, path, tc.needs); got != tc.want {
			t.Errorf("subject at %v, event at %v: %v, want %v", tc.holds, tc.needs, got, tc.want)
		}
	}
}
