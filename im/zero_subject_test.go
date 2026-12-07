// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The zero contract.Subject is no one (B7, owner decision B-O4): every gate
// of im refuses it, even against a dispatcher whose access check grants
// everything — the refusal comes before the check is asked.

func TestZeroSubjectIsRefusedAtTheReadGate(t *testing.T) {
	t.Parallel()
	d := &grantingDispatcher{}
	path := ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	resp := HandleReadRequest(context.Background(), d, contract.Subject{}, ReadRequest{AttributeRequests: []ConcreteAttributePath{path}})
	if len(resp.Reports) != 1 || !resp.Reports[0].IsStatus || resp.Reports[0].Status.Status != StatusUnsupportedAccess {
		t.Fatalf("reports %+v, want one UnsupportedAccess", resp.Reports)
	}
	if len(d.checked) != 0 {
		t.Errorf("the access check was asked for fabrics %v", d.checked)
	}
}

func TestZeroSubjectIsRefusedAtTheWriteGate(t *testing.T) {
	t.Parallel()
	d := &grantingDispatcher{}
	path := ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0x4001, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	resp := HandleWriteRequest(context.Background(), d, contract.Subject{}, WriteRequest{Writes: []AttributeWrite{{Path: path, Value: AttributeValue{Value: uint16(1)}}}})
	if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != StatusUnsupportedAccess {
		t.Fatalf("responses %+v, want one UnsupportedAccess", resp.Responses)
	}
	if len(d.written) != 0 || len(d.checked) != 0 {
		t.Errorf("wrote %v, asked the access check for %v; want neither", d.written, d.checked)
	}
}

func TestZeroSubjectIsRefusedAtTheInvokeGate(t *testing.T) {
	t.Parallel()
	d := &grantingDispatcher{}
	path := ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: 2, HasEndpoint: true, HasCluster: true, HasCommand: true}
	resp := HandleInvokeRequest(context.Background(), d, contract.Subject{}, InvokeRequest{Invokes: []CommandInvocation{{Path: path}}})
	if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != StatusUnsupportedAccess {
		t.Fatalf("responses %+v, want one UnsupportedAccess", resp.Responses)
	}
	if len(d.invoked) != 0 || len(d.checked) != 0 {
		t.Errorf("ran %v, asked the access check for %v; want neither", d.invoked, d.checked)
	}
}

func TestZeroSubjectIsRefusedAtTheGroupGates(t *testing.T) {
	t.Parallel()
	d := &grantingDispatcher{}
	toggle := InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(6, 2)}}
	if report := HandleGroupInvoke(context.Background(), d, contract.Subject{}, toggle, nil); report.Processed || len(report.Dispatched) != 0 {
		t.Errorf("group invoke of the zero subject: %+v, want nothing processed", report)
	}
	write := WriteRequest{SuppressResponse: true, Writes: []AttributeWrite{{Path: ConcreteAttributePath{Cluster: 6, Attribute: 0x4001, HasCluster: true, HasAttribute: true}, Value: AttributeValue{Value: uint16(1)}}}}
	HandleGroupWriteRequest(context.Background(), d, contract.Subject{}, write)
	if len(d.invoked) != 0 || len(d.written) != 0 || len(d.checked) != 0 {
		t.Errorf("ran %v, wrote %v, asked the access check for %v; want none", d.invoked, d.written, d.checked)
	}
}

func TestZeroSubjectIsRefusedByTheSubjectCheck(t *testing.T) {
	t.Parallel()
	d := &grantingDispatcher{}
	for _, s := range []contract.Subject{{}, {Fabric: 1, NodeID: 0x1234}, contract.InternalSubject()} {
		if got := checkSubjectACL(context.Background(), d, s, 1, 6, 1); got != StatusUnsupportedAccess {
			t.Errorf("checkSubjectACL(%v) = %v, want UnsupportedAccess", s.AuthMode, got)
		}
	}
	if len(d.checked) != 0 {
		t.Errorf("the access check was asked for fabrics %v", d.checked)
	}
}

func TestZeroSubjectReadsNoEvent(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{Checker: &grantingDispatcher{}}
	if got := AuthorizeEventReports(context.Background(), auth, []EventReport{plainEventReport()}); len(got) != 0 {
		t.Errorf("events of the zero subject: %+v, want none", got)
	}
}

// TestPASEGrantFollowsTheAuthModeOnly: the implicit Administer of the
// commissioning channel is the PASE auth mode's — neither a fabric of 0 nor
// a context that once carried PASE grants it to a CASE subject.
func TestPASEGrantFollowsTheAuthModeOnly(t *testing.T) {
	t.Parallel()
	deny := &recordingACL{}
	path := ConcreteCommandPath{Endpoint: 0, Cluster: 0x003E, Command: 0x0A, HasEndpoint: true, HasCluster: true, HasCommand: true}
	req := InvokeRequest{Invokes: []CommandInvocation{{Path: path}}}
	paseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: contract.AuthModePASE})
	resp := HandleInvokeRequest(paseCtx, deny, contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 1, NodeID: 0x1234}, req)
	if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != StatusUnsupportedAccess {
		t.Errorf("CASE subject in a PASE-stamped context: %+v, want UnsupportedAccess", resp.Responses)
	}
	resp = HandleInvokeRequest(context.Background(), deny, contract.Subject{AuthMode: contract.AuthModePASE, Fabric: 1}, req)
	if len(resp.Responses) != 1 || resp.Responses[0].Status.Status == StatusUnsupportedAccess {
		t.Errorf("PASE subject: %+v, want the command past the access check", resp.Responses)
	}
}

// TestGroupSubjectReachesTheAccessCheck: a group command asks the access
// check with the group subject itself — its auth mode, fabric and group.
func TestGroupSubjectReachesTheAccessCheck(t *testing.T) {
	t.Parallel()
	d := &recordingACL{grant: true}
	subject := contract.Subject{AuthMode: contract.AuthModeGroup, Fabric: 7, Group: contract.GroupSubject{GroupID: 0x0101, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2}}}
	HandleGroupInvoke(contract.WithSubject(context.Background(), subject), d, subject, InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(6, 2)}}, nil)
	if len(d.subjects) == 0 {
		t.Fatal("the access check was not asked")
	}
	for _, got := range d.subjects {
		if !got.IsGroup() || got.Fabric != 7 || got.Group.GroupID != 0x0101 || !got.Group.HasValidMapping {
			t.Errorf("the access check saw %+v, want the group subject", got)
		}
	}
}

// recordingACL is a grantingDispatcher whose access check records the
// subject it is asked for and grants only when grant is set.
type recordingACL struct {
	grantingDispatcher
	grant    bool
	subjects []contract.Subject
}

func (d *recordingACL) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, _ uint8) StatusCode {
	d.subjects = append(d.subjects, subject)
	if d.grant {
		return StatusSuccess
	}
	return StatusUnsupportedAccess
}
