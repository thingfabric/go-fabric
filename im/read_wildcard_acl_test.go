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

// endpointScopedACLDispatcher expands a wildcard-endpoint read into concrete
// results on endpoints 1, 2 and 3 for the requested cluster, and grants ACL on
// exactly one endpoint. It reproduces the partial-wildcard-read scenario where
// an endpoint-scoped ACL entry must be re-checked per RESOLVED endpoint rather
// than once against endpoint 0. Mirrors matter.js readAttributeForWildcard,
// which asks session.authorityAt at the resolved cluster's location and
// leaves an attribute it does not grant out (AttributeReadResponse.ts:408-415).
type endpointScopedACLDispatcher struct {
	testCapabilities

	allowedEndpoint uint16
}

// Version implements [im.Dispatcher].
func (*endpointScopedACLDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *endpointScopedACLDispatcher) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	if p.HasEndpoint {
		r := p
		if !r.HasAttribute {
			r.Attribute, r.HasAttribute = 0, true
		}
		return []ReadResult{{Path: r, Value: AttributeValue{Value: true}, Status: contract.StatusSuccess}}
	}
	// Wildcard endpoint → expand across endpoints 1, 2, 3, resolving the
	// concrete cluster the request named (p.HasCluster == true here).
	out := make([]ReadResult, 0, 3)
	for _, ep := range []uint16{1, 2, 3} {
		r := p
		r.Endpoint, r.HasEndpoint = datatype.EndpointNumber(ep), true
		r.Attribute, r.HasAttribute = 0, true
		out = append(out, ReadResult{Path: r, Value: AttributeValue{Value: true}, Status: contract.StatusSuccess})
	}
	return out
}

func (d *endpointScopedACLDispatcher) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *endpointScopedACLDispatcher) Invoke(_ context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	return InvokeResult{Path: p, Status: contract.StatusSuccess}
}

func (d *endpointScopedACLDispatcher) CheckACL(_ context.Context, subject contract.Subject, endpoint datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	fabricIndex := subject.Fabric
	if fabricIndex == 0 {
		return contract.StatusSuccess // PASE bypass
	}
	if endpoint == datatype.EndpointNumber(d.allowedEndpoint) {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

var (
	_ Dispatcher = (*endpointScopedACLDispatcher)(nil)
	_ ACLChecker = (*endpointScopedACLDispatcher)(nil)
)

// TestHandleReadRequest_WildcardEndpoint_PerEndpointACL verifies that a
// wildcard-endpoint + concrete-cluster read is authorized PER RESOLVED
// endpoint: with an ACL granting cluster 0x0006 only on endpoint 2, the read
// returns exactly one data report for endpoint 2, and endpoints 1 and 3 are
// SILENTLY OMITTED (Matter §8.4.3.2 — a wildcard read discloses only
// authorized paths), never surfaced as an UnsupportedAccess status.
//
// An ACL pre-check that ran once against endpoint 0 (the wildcard
// placeholder) and then expanded to every endpoint with no per-endpoint
// recheck would leak or wrongly deny whole clusters.
func TestHandleReadRequest_WildcardEndpoint_PerEndpointACL(t *testing.T) {
	t.Parallel()
	d := &endpointScopedACLDispatcher{allowedEndpoint: 2}
	req := ReadRequest{
		AttributeRequests: []ConcreteAttributePath{
			// Wildcard endpoint (HasEndpoint=false), concrete cluster 0x0006.
			{Cluster: 0x0006, HasCluster: true},
		},
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}) // fabricIndex=1

	rd := HandleReadRequest(ctx, d, contract.SubjectOf(ctx), req)

	if len(rd.Reports) != 1 {
		t.Fatalf("reports=%d, want 1 (only the authorized endpoint), got %+v", len(rd.Reports), rd.Reports)
	}
	rep := rd.Reports[0]
	if rep.IsStatus {
		t.Fatalf("wildcard-expanded report must be data, not a status; got status=%v", rep.Status.Status)
	}
	if rep.Path.Endpoint != 2 {
		t.Fatalf("report endpoint=%d, want 2 (the only ACL-granted endpoint)", rep.Path.Endpoint)
	}
}

// TestHandleReadRequest_ConcreteDenied_StillReturnsStatus verifies that a
// FULLY-CONCRETE denied read (explicit endpoint + cluster + attribute) still
// returns an AttributeStatusIB(UnsupportedAccess) — the wildcard's silent
// omission must not hide a legitimately-denied concrete read. Mirrors matter.js
// addConcrete, whose #authorize adds the status on denial (AccessLevel.View,
// AttributeReadResponse.ts:250-252; limits.readLevel,
// AttributeReadResponse.ts:272-274).
func TestHandleReadRequest_ConcreteDenied_StillReturnsStatus(t *testing.T) {
	t.Parallel()
	d := &endpointScopedACLDispatcher{allowedEndpoint: 2}
	req := ReadRequest{
		AttributeRequests: []ConcreteAttributePath{
			// Concrete endpoint 3 (denied), cluster 0x0006, attribute 0.
			{Endpoint: 3, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, Attribute: 0, HasAttribute: true},
		},
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	rd := HandleReadRequest(ctx, d, contract.SubjectOf(ctx), req)

	if len(rd.Reports) != 1 {
		t.Fatalf("reports=%d, want 1 status report", len(rd.Reports))
	}
	rep := rd.Reports[0]
	if !rep.IsStatus {
		t.Fatal("denied concrete read must return an IsStatus report")
	}
	if rep.Status.Status != contract.StatusUnsupportedAccess {
		t.Fatalf("status=%v, want UnsupportedAccess (0x7E)", rep.Status.Status)
	}
}

// TestHandleReadRequest_WildcardEndpoint_AllDenied_OmitsAll verifies that when
// no endpoint is authorized, a wildcard read returns ZERO reports (every
// expanded result omitted) rather than a status report.
func TestHandleReadRequest_WildcardEndpoint_AllDenied_OmitsAll(t *testing.T) {
	t.Parallel()
	d := &endpointScopedACLDispatcher{allowedEndpoint: 99} // matches no expanded endpoint
	req := ReadRequest{
		AttributeRequests: []ConcreteAttributePath{
			{Cluster: 0x0006, HasCluster: true},
		},
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	rd := HandleReadRequest(ctx, d, contract.SubjectOf(ctx), req)

	if len(rd.Reports) != 0 {
		t.Fatalf("reports=%d, want 0 (all wildcard-expanded results omitted), got %+v", len(rd.Reports), rd.Reports)
	}
}
