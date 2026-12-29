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

// grantingDispatcher grants every access check it is asked and records what
// reaches it: the gates in front of it are what the tests measure.
type grantingDispatcher struct {
	testCapabilities

	checked []uint8 // the fabric index of every CheckACL call
	invoked []ConcreteCommandPath
	written []ConcreteAttributePath
}

// Version implements [im.Dispatcher].
func (*grantingDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *grantingDispatcher) Read(_ context.Context, subject contract.Subject, p ConcreteAttributePath) []ReadResult {
	return []ReadResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *grantingDispatcher) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, _ AttributeValue) []WriteResult {
	d.written = append(d.written, p)
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *grantingDispatcher) Invoke(ctx context.Context, subject contract.Subject, p ConcreteCommandPath, _ any) InvokeResult {
	d.invoked = append(d.invoked, p)
	return InvokeResult{Path: p, Status: AuthorityAt(ctx, p.Endpoint, p.Cluster, 5)}
}

// InvokeAuthorized expands a wildcard-endpoint command to endpoints 2 and 3.
func (d *grantingDispatcher) InvokeAuthorized(ctx context.Context, subject contract.Subject, p WildcardCommandPath, f any, authorize CommandAuthorizer) []InvokeResult {
	var out []InvokeResult
	for _, ep := range []uint16{2, 3} {
		if !authorize(datatype.EndpointNumber(ep), p.Cluster, p.Command).IsSuccess() {
			continue
		}
		at := p.At(datatype.EndpointNumber(ep))
		out = append(out, d.Invoke(ctx, subject, at, f))
	}
	return out
}

// WriteAuthorized expands a wildcard-endpoint write to endpoints 2 and 3.
func (d *grantingDispatcher) WriteAuthorized(ctx context.Context, subject contract.Subject, p ConcreteAttributePath, v AttributeValue, authorize WriteAuthorizer) []WriteResult {
	if p.HasEndpoint {
		return d.Write(ctx, subject, p, v)
	}
	var out []WriteResult
	for _, ep := range []uint16{2, 3} {
		if authorize != nil && !authorize(datatype.EndpointNumber(ep), p.Cluster, p.Attribute).IsSuccess() {
			continue
		}
		at := p
		at.Endpoint, at.HasEndpoint = datatype.EndpointNumber(ep), true
		out = append(out, d.Write(ctx, subject, at, v)...)
	}
	return out
}

func (d *grantingDispatcher) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.Privilege) contract.Status {
	fabric := subject.Fabric
	d.checked = append(d.checked, uint8(fabric))
	return contract.StatusSuccess
}

var (
	_ Dispatcher         = (*grantingDispatcher)(nil)
	_ AuthorizingInvoker = (*grantingDispatcher)(nil)
	_ AuthorizingWriter  = (*grantingDispatcher)(nil)
	_ ACLChecker         = (*grantingDispatcher)(nil)
)

// TestHasAccessingFabric pins the one predicate every gate of this package
// asks: a fabric index names a fabric from 1 to 254 (matter.js
// packages/model/src/standard/elements/fabric-index.element.ts:12-15 at
// 2fc8945be, constraint "1 to 254"); 0 is a session without one and 255 the
// index of a session whose fabric the bridge could not name
// (endpoint.FabricIndexUnresolvable).
func TestHasAccessingFabric(t *testing.T) {
	t.Parallel()
	for index, want := range map[uint8]bool{0: false, 1: true, 7: true, 254: true, 255: false} {
		if got := HasAccessingFabric(datatype.FabricIndex(index)); got != want {
			t.Errorf("HasAccessingFabric(%d) = %v, want %v", index, got, want)
		}
	}
}

// TestGatesTreatAnUnresolvableFabricAsNoFabric holds every gate of the
// package to the same reading of "no accessing fabric": the index 0 and the
// unresolvable index 255 are refused alike, whatever the access-control
// source behind the gate would grant: the fabric-scoped invoke and write
// gates, the subject's access check and the group authorizer. matter.js
// asks `!this.session.fabric` at its fabric-scope checks
// (limits.fabricScoped, CommandInvokeResponse.ts:293-296 and
// limits.fabricScoped, CommandInvokeResponse.ts:394;
// limits.fabricScoped, AttributeWriteResponse.ts:255-258, at 2fc8945be);
// no reference
// models an index it cannot resolve, so reading it as "no fabric" is this
// module's fail-closed rule.
func TestGatesTreatAnUnresolvableFabricAsNoFabric(t *testing.T) {
	t.Parallel()
	const (
		groupKeyManagement uint32 = 0x003F
		keySetRead         uint32 = 0x01 // "F A": fabric-scoped
		groupKeyMap        uint32 = 0x0000
		onOff              uint32 = 0x0006
		toggle             uint32 = 0x02
		onTime             uint32 = 0x4001
	)
	for _, index := range []uint8{0, 255} {
		pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: datatype.FabricIndex(index)})
		cas := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(index), NodeID: 0x77})

		// The fabric-scoped invoke gate, concrete and wildcard, on the
		// commissioning channel (whose implicit Administer passes the
		// access check).
		d := &grantingDispatcher{}
		resp := HandleInvokeRequest(pase, d, contract.SubjectOf(pase), InvokeRequest{Invokes: []CommandInvocation{{
			Path: ConcreteCommandPath{Endpoint: 0, Cluster: datatype.ClusterID(groupKeyManagement), Command: datatype.CommandID(keySetRead)},
		}}})
		if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusUnsupportedAccess || len(d.invoked) != 0 {
			t.Errorf("fabric %d, PASE: KeySetRead answered %+v and ran %v, want UnsupportedAccess and no dispatch", index, resp.Responses, d.invoked)
		}
		d = &grantingDispatcher{}
		HandleInvokeRequest(pase, d, contract.SubjectOf(pase), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(datatype.ClusterID(groupKeyManagement), datatype.CommandID(keySetRead))}})
		if len(d.invoked) != 0 {
			t.Errorf("fabric %d, PASE: wildcard KeySetRead ran on %v, want no endpoint", index, d.invoked)
		}

		// The subject's access check, where the session is not PASE: the
		// access-control source is not asked at all.
		d = &grantingDispatcher{}
		resp = HandleInvokeRequest(cas, d, contract.SubjectOf(cas), InvokeRequest{Invokes: []CommandInvocation{{
			Path: ConcreteCommandPath{Endpoint: 2, Cluster: datatype.ClusterID(onOff), Command: datatype.CommandID(toggle)},
		}}})
		if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusUnsupportedAccess || len(d.invoked) != 0 || len(d.checked) != 0 {
			t.Errorf("fabric %d, not PASE: Toggle answered %+v, ran %v, asked the ACL for %v; want UnsupportedAccess, no dispatch, no ACL lookup", index, resp.Responses, d.invoked, d.checked)
		}
		d = &grantingDispatcher{}
		HandleInvokeRequest(cas, d, contract.SubjectOf(cas), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(datatype.ClusterID(onOff), datatype.CommandID(toggle))}})
		if len(d.invoked) != 0 || len(d.checked) != 0 {
			t.Errorf("fabric %d, not PASE: wildcard Toggle ran on %v, asked the ACL for %v", index, d.invoked, d.checked)
		}
		d = &grantingDispatcher{}
		wr := HandleWrite(cas, d, contract.SubjectOf(cas), WriteRequest{Writes: []AttributeWrite{{
			Path: ConcreteAttributePath{Endpoint: 2, Cluster: datatype.ClusterID(onOff), Attribute: datatype.AttributeID(onTime), HasEndpoint: true, HasCluster: true, HasAttribute: true},
		}}}).Response
		if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusUnsupportedAccess || len(d.written) != 0 || len(d.checked) != 0 {
			t.Errorf("fabric %d, not PASE: OnTime write answered %+v, stored %v, asked the ACL for %v", index, wr.Responses, d.written, d.checked)
		}
		d = &grantingDispatcher{}
		HandleWrite(cas, d, contract.SubjectOf(cas), WriteRequest{Writes: []AttributeWrite{{
			Path: ConcreteAttributePath{Cluster: datatype.ClusterID(onOff), Attribute: datatype.AttributeID(onTime), HasCluster: true, HasAttribute: true},
		}}})
		if len(d.written) != 0 || len(d.checked) != 0 {
			t.Errorf("fabric %d, not PASE: wildcard OnTime write stored %v, asked the ACL for %v", index, d.written, d.checked)
		}
		d = &grantingDispatcher{}
		if got := checkSubjectACL(cas, d, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(index), NodeID: 0x77}, 2, datatype.ClusterID(onOff), 1); got != contract.StatusUnsupportedAccess || len(d.checked) != 0 {
			t.Errorf("fabric %d: checkSubjectACL = %v after asking the ACL for %v, want UnsupportedAccess without a lookup", index, got, d.checked)
		}

		// The fabric-scoped write gate.
		d = &grantingDispatcher{}
		wr = HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{
			Path: ConcreteAttributePath{Endpoint: 0, Cluster: datatype.ClusterID(groupKeyManagement), Attribute: datatype.AttributeID(groupKeyMap), HasEndpoint: true, HasCluster: true, HasAttribute: true},
		}}}).Response
		if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusUnsupportedAccess || len(d.written) != 0 {
			t.Errorf("fabric %d, PASE: GroupKeyMap write answered %+v and stored %v", index, wr.Responses, d.written)
		}

		// The group authorizer.
		d = &grantingDispatcher{}
		group := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: datatype.FabricIndex(index), Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2, 3}}})
		HandleGroupInvoke(group, d, contract.SubjectOf(group), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(datatype.ClusterID(onOff), datatype.CommandID(toggle))}}, nil)
		if len(d.invoked) != 0 || len(d.checked) != 0 {
			t.Errorf("fabric %d: group Toggle ran on %v, asked the ACL for %v", index, d.invoked, d.checked)
		}
	}
}

// TestGatesPassAnAccessingFabric is the other side: with a fabric the same
// requests reach the access-control source and the dispatcher — a CASE
// subject's command and write, a fabric-scoped command and write over the
// commissioning channel after AddNOC, a group command — for the first and
// the last index a fabric can have.
func TestGatesPassAnAccessingFabric(t *testing.T) {
	t.Parallel()
	for _, index := range []uint8{1, 254} {
		pase := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: datatype.FabricIndex(index)})
		cas := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(index), NodeID: 0x77})

		d := &grantingDispatcher{}
		resp := HandleInvokeRequest(pase, d, contract.SubjectOf(pase), InvokeRequest{Invokes: []CommandInvocation{{
			Path: ConcreteCommandPath{Endpoint: 0, Cluster: 0x003F, Command: 0x01},
		}}})
		if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusSuccess || len(d.invoked) != 1 {
			t.Errorf("fabric %d, PASE after AddNOC: KeySetRead answered %+v, ran %v", index, resp.Responses, d.invoked)
		}
		d = &grantingDispatcher{}
		resp = HandleInvokeRequest(cas, d, contract.SubjectOf(cas), InvokeRequest{Invokes: []CommandInvocation{{
			Path: ConcreteCommandPath{Endpoint: 2, Cluster: 0x0006, Command: 0x02},
		}}})
		if len(resp.Responses) != 1 || resp.Responses[0].Status.Status != contract.StatusSuccess || len(d.invoked) != 1 || len(d.checked) == 0 || d.checked[0] != index {
			t.Errorf("fabric %d, CASE: Toggle answered %+v, ran %v, asked the ACL for %v", index, resp.Responses, d.invoked, d.checked)
		}
		d = &grantingDispatcher{}
		wr := HandleWrite(cas, d, contract.SubjectOf(cas), WriteRequest{Writes: []AttributeWrite{{
			Path: ConcreteAttributePath{Endpoint: 2, Cluster: 0x0006, Attribute: 0x4001, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		}}}).Response
		if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusSuccess || len(d.written) != 1 {
			t.Errorf("fabric %d, CASE: OnTime write answered %+v, stored %v", index, wr.Responses, d.written)
		}
		d = &grantingDispatcher{}
		wr = HandleWrite(pase, d, contract.SubjectOf(pase), WriteRequest{Writes: []AttributeWrite{{
			Path: ConcreteAttributePath{Endpoint: 0, Cluster: 0x003F, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		}}}).Response
		if len(wr.Responses) != 1 || wr.Responses[0].Status.Status != contract.StatusSuccess || len(d.written) != 1 {
			t.Errorf("fabric %d, PASE after AddNOC: GroupKeyMap write answered %+v, stored %v", index, wr.Responses, d.written)
		}
		d = &grantingDispatcher{}
		group := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: datatype.FabricIndex(index), Group: contract.GroupSubject{GroupID: 1, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{2, 3}}})
		HandleGroupInvoke(group, d, contract.SubjectOf(group), InvokeRequest{Invokes: []CommandInvocation{wildcardInvoke(0x0006, 0x02)}}, nil)
		if len(d.invoked) != 2 {
			t.Errorf("fabric %d: group Toggle ran on %v, want endpoints 2 and 3", index, d.invoked)
		}
	}
}
