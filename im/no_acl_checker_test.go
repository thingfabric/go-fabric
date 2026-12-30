// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// noACLDispatcher serves everything and counts what it runs; it has no
// ACLChecker.
type noACLDispatcher struct {
	testCapabilities
	reads, writes, invokes int
}

// Version implements [im.Dispatcher].
func (*noACLDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *noACLDispatcher) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	d.reads++
	return []ReadResult{{Path: p, Status: contract.StatusSuccess, Value: AttributeValue{Value: uint8(1)}}}
}

func (d *noACLDispatcher) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	d.writes++
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *noACLDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	d.invokes++
	return InvokeResult{Path: p, Status: contract.StatusSuccess}
}

// TestDispatcherWithoutACLCheckerDenies: a Dispatcher without an
// [ACLChecker] denies a CASE subject's read, write and invoke —
// UNSUPPORTED_ACCESS, nothing run — as the group path and [AuthorityAt]
// do; matter.js judges every peer's request by an access control
// that grants nothing without an entry. A PASE session keeps its implicit
// grant. "No ACL" is endpoint.UnenforcedACL's, a checker that grants.
func TestDispatcherWithoutACLCheckerDenies(t *testing.T) {
	t.Parallel()
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1234, FabricFiltered: true})
	paseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	attr := ConcreteAttributePath{Endpoint: 0, Cluster: 0x0028, Attribute: 0x0005, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	cmd := ConcreteCommandPath{Endpoint: 0, Cluster: 0x003E, Command: 0x0A}
	write := WriteRequest{Writes: []AttributeWrite{{Path: attr, Value: AttributeValue{Value: "x"}}}}
	invoke := InvokeRequest{Invokes: []CommandInvocation{{Path: cmd}}}
	read := ReadRequest{AttributeRequests: []ConcreteAttributePath{attr}}

	d := &noACLDispatcher{}
	wr := HandleWrite(caseCtx, d, contract.SubjectOf(caseCtx), write).Response
	if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("CASE write: %+v, want UNSUPPORTED_ACCESS", wr)
	}
	ir := HandleInvokeRequest(caseCtx, d, contract.SubjectOf(caseCtx), invoke)
	if len(ir.Responses) != 1 || !ir.Responses[0].IsStatus || ir.Responses[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("CASE invoke: %+v, want UNSUPPORTED_ACCESS", ir)
	}
	rd := HandleReadRequest(caseCtx, d, contract.SubjectOf(caseCtx), read)
	if len(rd.Reports) != 1 || !rd.Reports[0].IsStatus || rd.Reports[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Errorf("CASE read: %+v, want UNSUPPORTED_ACCESS", rd.Reports)
	}
	if d.writes != 0 || d.invokes != 0 || d.reads != 0 {
		t.Errorf("a denied subject ran %d writes, %d invokes, %d reads", d.writes, d.invokes, d.reads)
	}
	// Events: an authorizer without a Checker denies as the dispatcher
	// does; PASE keeps its grant.
	ev := []EventReport{{Path: ConcreteEventPath{Endpoint: 0, Cluster: 0x0028, Event: 0x00, HasEndpoint: true, HasCluster: true, HasEvent: true}, Number: 1}}
	noChecker := EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1234}}
	if noChecker.Allows(caseCtx, 0, 0x0028) {
		t.Error("CASE event read without a Checker: allowed, want denied")
	}
	if got := AuthorizeEventReports(caseCtx, noChecker, ev); len(got) != 0 {
		t.Errorf("CASE events without a Checker: %+v, want none", got)
	}
	paseNoChecker := EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}
	if !paseNoChecker.Allows(paseCtx, 0, 0x0028) || len(AuthorizeEventReports(paseCtx, paseNoChecker, ev)) != 1 {
		t.Error("PASE events without a Checker: denied, want the implicit grant")
	}

	p := &noACLDispatcher{}
	if wr := HandleWrite(paseCtx, p, contract.SubjectOf(paseCtx), write).Response; len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusSuccess {
		t.Errorf("PASE write: %+v, want SUCCESS", wr)
	}
	if ir := HandleInvokeRequest(paseCtx, p, contract.SubjectOf(paseCtx), invoke); len(ir.Responses) != 1 || ir.Responses[0].Status.Status != contract.StatusSuccess {
		t.Errorf("PASE invoke: %+v, want SUCCESS", ir)
	}
}

// noResponseDispatcher answers every command with [NoResponse].
type noResponseDispatcher struct {
	testCapabilities
	noACLDispatcher
}

// Version implements [im.Dispatcher].
func (*noResponseDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (*noResponseDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	return InvokeResult{Path: p, Status: contract.StatusSuccess, Response: NoResponse{}}
}

// TestNoResponseLeavesTheCommandOut: a command whose handler answers
// [NoResponse] has no entry in the InvokeResponse.
func TestNoResponseLeavesTheCommandOut(t *testing.T) {
	t.Parallel()
	cmd := ConcreteCommandPath{Endpoint: 0, Cluster: 0x0031, Command: 0x06}
	ir := HandleInvokeRequest(unchecked(), &noResponseDispatcher{}, contract.SubjectOf(unchecked()), InvokeRequest{Invokes: []CommandInvocation{{Path: cmd}}})
	if len(ir.Responses) != 0 {
		t.Fatalf("responses = %+v, want none", ir.Responses)
	}
}

// wildcardNoResponseDispatcher answers a wildcard-endpoint command on two
// endpoints, the first with [NoResponse].
type wildcardNoResponseDispatcher struct {
	testCapabilities
	noACLDispatcher
}

// Version implements [im.Dispatcher].
func (*wildcardNoResponseDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (*wildcardNoResponseDispatcher) InvokeAuthorized(_ context.Context, subject contract.Subject, p WildcardCommandPath, _ any, _ CommandAuthorizer) []InvokeResult {
	a, b := p.At(0), p.At(1)
	return []InvokeResult{{Path: a, Status: contract.StatusSuccess, Response: NoResponse{}}, {Path: b, Status: contract.StatusSuccess}}
}

// TestWildcardNoResponseLeavesTheCommandOut: a wildcard-endpoint command
// whose handler answers [NoResponse] at an endpoint has no entry there —
// not a CommandDataIB of the sentinel.
func TestWildcardNoResponseLeavesTheCommandOut(t *testing.T) {
	t.Parallel()
	cmd := WildcardCommandPath{Cluster: 0x0031, Command: 0x06}
	ir := HandleInvokeRequest(unchecked(), &wildcardNoResponseDispatcher{}, contract.SubjectOf(unchecked()), InvokeRequest{Invokes: []CommandInvocation{{Path: cmd}}})
	if len(ir.Responses) != 1 || ir.Responses[0].Path.Endpoint != 1 {
		t.Fatalf("responses = %+v, want endpoint 1's alone", ir.Responses)
	}
}
