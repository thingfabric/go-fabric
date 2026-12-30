// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
)

// lockoutACL is a dispatcher whose ACL grants Administer until the ACL
// attribute (0, 0x001F, 0) is written with an empty list — the REPLACE-ALL
// that opens a chunked ACL write — and nothing after it.
type lockoutACL struct {
	testCapabilities

	emptied bool
	writes  int
}

// Version implements [im.Dispatcher].
func (*lockoutACL) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *lockoutACL) Read(context.Context, contract.Subject, ConcreteAttributePath) []ReadResult {
	return nil
}

func (d *lockoutACL) Write(_ context.Context, subject contract.Subject, p ConcreteAttributePath, v AttributeValue) []WriteResult {
	d.writes++
	if l, ok := v.Value.([]int); ok && len(l) == 0 && !p.ListAppend {
		d.emptied = true
	}
	return []WriteResult{{Path: p, Status: contract.StatusSuccess}}
}

func (d *lockoutACL) Invoke(context.Context, contract.Subject, ConcreteCommandPath, any) InvokeResult {
	return InvokeResult{}
}

func (d *lockoutACL) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	if d.emptied {
		return contract.StatusUnsupportedAccess
	}
	return contract.StatusSuccess
}

// TestChunkedWriteIsAuthorizedOnce pins connectedhomeip's
// WriteHandler::CheckWriteAccess (mLastSuccessfullyWrittenPath,
// src/app/WriteHandler.cpp:830-847),
// which checks a path again only after another one came between: the appends
// that follow a successful REPLACE-ALL of the same attribute in one
// WriteRequest are not re-authorized, so an administrator rewriting the ACL in
// chunks keeps the write its own empty replace would otherwise revoke
// (connectedhomeip's TC-ACL-2.6, 2.8). A different attribute in between, or a
// later request, is authorized again — a write of the attribute itself there,
// as an append after another attribute or alone is BUSY
// (InteractionServer.ts:516-536 at 2fc8945be).
func TestChunkedWriteIsAuthorizedOnce(t *testing.T) {
	t.Parallel()
	acl := ConcreteAttributePath{Endpoint: 0, Cluster: 0x001F, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	appendPath := acl
	appendPath.ListAppend = true
	other := ConcreteAttributePath{Endpoint: 0, Cluster: 0x0028, Attribute: 5, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})

	d := &lockoutACL{}
	resp := HandleWrite(ctx, d, contract.SubjectOf(ctx), WriteRequest{Writes: []AttributeWrite{
		{Path: acl, Value: AttributeValue{Value: []int{}}},
		{Path: appendPath, Value: AttributeValue{Value: 1}},
		{Path: appendPath, Value: AttributeValue{Value: 2}},
		{Path: other, Value: AttributeValue{Value: "x"}},
		{Path: acl, Value: AttributeValue{Value: []int{3}}},
	}}).Response
	want := []contract.Status{contract.StatusSuccess, contract.StatusSuccess, contract.StatusSuccess, contract.StatusUnsupportedAccess, contract.StatusUnsupportedAccess}
	if len(resp.Responses) != len(want) {
		t.Fatalf("%d responses, want %d", len(resp.Responses), len(want))
	}
	for i, w := range want {
		if got := resp.Responses[i].Status.Status; got != w {
			t.Errorf("element %d: %v, want %v", i, got, w)
		}
	}
	if d.writes != 3 {
		t.Errorf("%d writes reached the dispatcher, want the replace and its two appends", d.writes)
	}
	next := HandleWrite(ctx, d, contract.SubjectOf(ctx), WriteRequest{Writes: []AttributeWrite{{Path: acl, Value: AttributeValue{Value: []int{4}}}}}).Response
	if got := next.Responses[0].Status.Status; got != contract.StatusUnsupportedAccess {
		t.Errorf("a later request's replace: %v, want UnsupportedAccess (authorized afresh)", got)
	}
}

// TestChunkedWriteIsAuthorizedOnceAcrossMessages pins that the
// authorize-once rule of [TestChunkedWriteIsAuthorizedOnce] carries over
// the chunks of one write interaction: the REPLACE-ALL in a message that
// announces more and the append in the next message, both under the
// interaction's [WriteTransaction], are authorized once — the append is
// not refused by the ACL its own replace emptied (connectedhomeip's
// TC-ACL-2.6, 2.8).
func TestChunkedWriteIsAuthorizedOnceAcrossMessages(t *testing.T) {
	t.Parallel()
	acl := ConcreteAttributePath{Endpoint: 0, Cluster: 0x001F, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	appendPath := acl
	appendPath.ListAppend = true
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x77})
	ctx = WithWriteTransaction(ctx, NewWriteTransaction(&WriteHolds{}))

	d := &lockoutACL{}
	first := HandleWrite(ctx, d, contract.SubjectOf(ctx), WriteRequest{
		MoreChunkedMessages: true,
		Writes:              []AttributeWrite{{Path: acl, Value: AttributeValue{Value: []int{}}}},
	}).Response
	if len(first.Responses) != 1 || first.Responses[0].Status.Status != contract.StatusSuccess {
		t.Fatalf("chunk 1 (REPLACE-ALL): %+v, want one Success", first.Responses)
	}
	second := HandleWrite(ctx, d, contract.SubjectOf(ctx), WriteRequest{
		Writes: []AttributeWrite{{Path: appendPath, Value: AttributeValue{Value: 1}}},
	}).Response
	if len(second.Responses) != 1 || second.Responses[0].Status.Status != contract.StatusSuccess {
		t.Fatalf("chunk 2 (append): %+v, want one Success: the append was authorized again against the emptied ACL", second.Responses)
	}
	if d.writes != 2 {
		t.Errorf("%d writes reached the dispatcher, want the replace and its append", d.writes)
	}
}

// TestListAppendWriteMark pins the list-append write mark.
func TestListAppendWriteMark(t *testing.T) {
	t.Parallel()
	if IsListAppendWrite(context.Background()) {
		t.Fatal("a plain context is marked")
	}
	if !IsListAppendWrite(WithListAppendWrite(context.Background())) {
		t.Fatal("the mark is lost")
	}
}
