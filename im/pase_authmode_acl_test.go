// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// paseAdoptedACLDispatcher denies every operational request whose
// fabricIndex is non-zero, exactly the way the real
// [endpoint.TopologyDispatcher] answers a subject that matches no ACE:
// after AddNOC the only stored entry is the default
// `[CaseAdminSubject]` ACE, which never covers subject node-id 0.
type paseAdoptedACLDispatcher struct {
	fakeDispatcher
}

// Version implements [im.Dispatcher].
func (*paseAdoptedACLDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *paseAdoptedACLDispatcher) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	fabricIndex := subject.Fabric
	if fabricIndex == 0 {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

var (
	_ Dispatcher = (*paseAdoptedACLDispatcher)(nil)
	_ ACLChecker = (*paseAdoptedACLDispatcher)(nil)
)

const (
	aclClusterID  datatype.ClusterID   = 0x001F
	aclAttributeI datatype.AttributeID = 0x0000
)

// paseAdoptedCtx is the context a commissioner's request carries after
// AddNOC: the PASE session has been adopted onto the new fabric
// (operational.Manager.AdoptFabricIndex), so fabricIndex is N and the
// subject is still node-id 0 — but the session's auth mode is PASE.
func paseAdoptedCtx(fabricIndex datatype.FabricIndex) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex})
	return contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())
}

// caseFabricCtx is the negative control: a CASE session on the same
// fabric with subject node-id 0. It carries no PASE auth mode, so the
// implicit Administer grant must NOT apply.
func caseFabricCtx(fabricIndex datatype.FabricIndex) context.Context {
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex})
	return contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.NodeID = 0; s.CATs = nil; return s }())
}

// TestPASEAdoptedSessionKeepsAdministerOnRead pins the matter.js rule that
// the implicit Administer grant is keyed on the session's auth mode, not on
// the fabric: FabricAccessControl.ts:189-191
// (`subjectDesc.authMode === Pase && subjectDesc.isCommissioning`), while
// OperationalCredentialsServer.ts:280-284 associates the new fabric with the
// very same PASE session.
func TestPASEAdoptedSessionKeepsAdministerOnRead(t *testing.T) {
	d := &paseAdoptedACLDispatcher{fakeDispatcher{readVal: AttributeValue{Value: true}, readStat: contract.StatusSuccess}}
	req := ReadRequest{AttributeRequests: []ConcreteAttributePath{
		{Endpoint: 0, HasEndpoint: true, Cluster: aclClusterID, HasCluster: true, Attribute: aclAttributeI, HasAttribute: true},
	}}

	rd := HandleReadRequest(paseAdoptedCtx(2), d, contract.SubjectOf(paseAdoptedCtx(2)), req)
	if len(rd.Reports) != 1 {
		t.Fatalf("reports=%d, want 1", len(rd.Reports))
	}
	if rd.Reports[0].IsStatus {
		t.Fatalf("adopted PASE read denied with status %v, want data", rd.Reports[0].Status.Status)
	}

	// Negative control: same fabric, same node-id 0, but CASE.
	rd = HandleReadRequest(caseFabricCtx(2), d, contract.SubjectOf(caseFabricCtx(2)), req)
	if len(rd.Reports) != 1 || !rd.Reports[0].IsStatus || rd.Reports[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("CASE node-id 0 read = %+v, want UnsupportedAccess status", rd.Reports)
	}
}

// TestPASEAdoptedSessionKeepsAdministerOnWrite covers the ACL write a
// commissioner sends over the adopted PASE session (AccessControl.ACL).
func TestPASEAdoptedSessionKeepsAdministerOnWrite(t *testing.T) {
	d := &paseAdoptedACLDispatcher{fakeDispatcher{writeStat: contract.StatusSuccess}}
	req := WriteRequest{Writes: []AttributeWrite{{
		Path:  ConcreteAttributePath{Endpoint: 0, HasEndpoint: true, Cluster: aclClusterID, HasCluster: true, Attribute: aclAttributeI, HasAttribute: true},
		Value: AttributeValue{Value: uint32(1)},
	}}}

	wr := HandleWrite(paseAdoptedCtx(2), d, contract.SubjectOf(paseAdoptedCtx(2)), req).Response
	if len(wr.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(wr.Responses))
	}
	if wr.Responses[0].Status.Status != contract.StatusSuccess {
		t.Fatalf("adopted PASE write = %v, want Success", wr.Responses[0].Status.Status)
	}

	wr = HandleWrite(caseFabricCtx(2), d, contract.SubjectOf(caseFabricCtx(2)), req).Response
	if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("CASE node-id 0 write = %+v, want UnsupportedAccess", wr.Responses)
	}
}

// TestPASEAdoptedSessionKeepsAdministerOnInvoke covers an Administer-level
// command (e.g. GroupKeyManagement.KeySetWrite) over the adopted PASE session.
func TestPASEAdoptedSessionKeepsAdministerOnInvoke(t *testing.T) {
	d := &paseAdoptedACLDispatcher{fakeDispatcher{invokeStat: contract.StatusSuccess}}
	req := InvokeRequest{Invokes: []CommandInvocation{{
		Path: ConcreteCommandPath{Endpoint: 0, Cluster: 0x003F, Command: 0x0000},
	}}}

	ir := HandleInvokeRequest(paseAdoptedCtx(2), d, contract.SubjectOf(paseAdoptedCtx(2)), req)
	if len(ir.Responses) != 1 {
		t.Fatalf("responses=%d, want 1", len(ir.Responses))
	}
	if ir.Responses[0].IsStatus && ir.Responses[0].Status.Status != contract.StatusSuccess {
		t.Fatalf("adopted PASE invoke = %v, want Success", ir.Responses[0].Status.Status)
	}

	ir = HandleInvokeRequest(caseFabricCtx(2), d, contract.SubjectOf(caseFabricCtx(2)), req)
	if len(ir.Responses) != 1 || !ir.Responses[0].IsStatus || ir.Responses[0].Status.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("CASE node-id 0 invoke = %+v, want UnsupportedAccess", ir.Responses)
	}
}

// TestIsPASEFromContextDefaultsFalse pins the safe default: a context with
// no auth-mode stamp is not PASE, so the implicit grant never applies to a
// request whose session type could not be resolved.
func TestIsPASEFromContextDefaultsFalse(t *testing.T) {
	if contract.InternalSubject().IsPASE() {
		t.Fatal("contract.SubjectOf(bare ctx).IsPASE() = true, want false")
	}
	if !contract.SubjectOf(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})).IsPASE() {
		t.Fatal("contract.SubjectOf(stamped ctx).IsPASE() = false, want true")
	}
}
