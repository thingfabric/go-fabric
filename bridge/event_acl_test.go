// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

// White-box tests for Bridge.authorizedEventReports (subscribe_events.go) — the
// ongoing event fan-out ACL + fabric-sensitive gate. Uses the same real
// AccessControl-on-root TopologyDispatcher scaffolding as subscribe_acl_test.go
// (newACLTestBridge / aclStoreFake) so the event path exercises the exact
// MinReadPrivilege / CheckACL wiring production uses, plus a real
// acldef.AccessControlEntryChangedEvent payload for the fabric-index extraction.

package bridge

import (
	"context"
	"testing"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// acEntryChangedReport builds an EventReport for the fabric-sensitive
// AccessControl.AccessControlEntryChanged event (endpoint 0, cluster 0x001F,
// event 0x00) whose payload record belongs to recordFabric.
func acEntryChangedReport(recordFabric uint8) im.EventReport {
	return im.EventReport{
		Path: im.ConcreteEventPath{
			Endpoint: 0, HasEndpoint: true,
			Cluster: 0x001F, HasCluster: true,
			Event: 0x00, HasEvent: true,
		},
		Number:   3,
		Priority: im.EventPriority(1),
		Data:     im.AttributeValue{Value: acldef.AccessControlEntryChangedEvent{FabricIndex: datatype.FabricIndex(recordFabric)}},
		Fabric:   datatype.FabricIndex(recordFabric), HasFabric: true,
	}
}

// TestAuthorizedEventReports_FabricSensitiveDroppedCrossFabric verifies that a
// fabric-2 subject holding Administer does NOT receive a fabric-1
// AccessControlEntryChanged event, while the owning fabric-1 subject does —
// path-ACL alone (both hold Administer) would otherwise leak the record across
// fabrics (Matter §8.4.3.2 / §9.10.9.1).
func TestAuthorizedEventReports_FabricSensitiveDroppedCrossFabric(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
			{FabricIndex: 2, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
		}}
		b := newACLTestBridge(t, fake)
		rec := acEntryChangedReport(1) // record owned by fabric 1

		// Owning fabric 1 (Administer) → kept.
		owning := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}}
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), owning, []im.EventReport{rec}); len(got) != 1 {
			t.Fatalf("owning fabric 1: want 1 event, got %d", len(got))
		}

		// Foreign fabric 2 (Administer, but not the owner) → dropped.
		foreign := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x2222}}
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), foreign, []im.EventReport{rec}); len(got) != 0 {
			t.Fatalf("foreign fabric 2 must not receive fabric 1's fabric-sensitive event: got %d", len(got))
		}
	})
}

// TestAuthorizedEventReports_NonAdministerDenied verifies that a fabric-1
// subject holding only View is denied the AccessControl event (Administer
// required), even though the record belongs to its own fabric.
func TestAuthorizedEventReports_NonAdministerDenied(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
		}}
		b := newACLTestBridge(t, fake)
		rec := acEntryChangedReport(1)

		target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}}
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), target, []im.EventReport{rec}); len(got) != 0 {
			t.Fatalf("View-only subject must be denied AccessControl events: got %d", len(got))
		}
	})
}

// TestAuthorizedEventReports_PASEBypass verifies that a PASE session passes
// the ACL gate — an empty ACL grants it nothing — while the fabric-sensitive
// record stays with its fabric: before AddNOC (fabricIndex==0) the record of
// fabric 1 is not disclosed, once AddNOC adopted the session onto fabric 1
// it is (matter.js EventReadResponse.ts:79, :344-352 at effbe2151).
func TestAuthorizedEventReports_PASEBypass(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{}
		b := newACLTestBridge(t, fake)
		rec := acEntryChangedReport(1)

		target := subTarget{subject: contract.Subject{AuthMode: datatype.AuthModeCASE}}
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), target, []im.EventReport{rec}); len(got) != 0 {
			t.Fatalf("fabric 0 without PASE: want no event, got %d", len(got))
		}
		target.subject.AuthMode = datatype.AuthModePASE
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), target, []im.EventReport{rec}); len(got) != 0 {
			t.Fatalf("PASE before AddNOC: want no event of fabric 1, got %d", len(got))
		}
		target.subject.Fabric = 1
		if got := b.authorizedEventReports(context.Background(), b.Dispatcher(), target, []im.EventReport{rec}); len(got) != 1 {
			t.Fatalf("PASE adopted onto fabric 1: want its own event, got %d", len(got))
		}
	})
}

// TestSubscribeRejectsEventPathsTheSubjectMayNotRead pins the establish
// decision for an event-only subscription: a path counts only when it
// resolves to a cluster whose events the subject may read. A View-only
// subject subscribing to AccessControlEntryChanged (Administer) matches
// nothing, so the subscription is rejected with INVALID_ACTION, as matter.js
// does (EventReadResponse.ts counts.existent excludes denied paths;
// ServerSubscription.ts "no attributes or events are matching").
// connectedhomeip's TC-ACE-1.2 step 14 expects it. An Administer subject's
// identical subscription counts.
func TestSubscribeRejectsEventPathsTheSubjectMayNotRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
		}}
		b := newACLTestBridge(t, fake)
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})

		aclEvent := im.SubscribeRequest{EventRequests: []im.ConcreteEventPath{{
			Endpoint: 0, HasEndpoint: true, Cluster: 0x001F, HasCluster: true, Event: 0x00, HasEvent: true,
		}}}
		if _, matched := b.primingReport(ctx, b.Dispatcher(), aclEvent); matched != 0 {
			t.Fatalf("View-only subject: AccessControlEntryChanged matched %d path(s), want 0 (INVALID_ACTION)", matched)
		}

		admin := newACLTestBridge(t, &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE},
		}})
		if _, matched := admin.primingReport(ctx, admin.Dispatcher(), aclEvent); matched != 1 {
			t.Fatalf("Administer subject: AccessControlEntryChanged matched %d path(s), want 1", matched)
		}
	})
}

// TestConcreteDeniedEventPathIsAnsweredWithAStatus pins that a concrete event
// path the subject may not read is answered with UNSUPPORTED_ACCESS rather
// than left out (matter.js EventReadResponse.ts #addConcrete); a wildcard is
// still skipped silently. connectedhomeip's TC-ACL-2.9 step 11.
func TestConcreteDeniedEventPathIsAnsweredWithAStatus(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newACLTestBridge(t, &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
		}})
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111, FabricFiltered: true})
		auth := b.eventReadAuthorizer(b.Dispatcher(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111})
		got, _ := im.NewEventReports(ctx, auth, nil, []im.ConcreteEventPath{
			{Endpoint: 0, HasEndpoint: true, Cluster: 0x001F, HasCluster: true, Event: 0, HasEvent: true},
			{Endpoint: 0, HasEndpoint: true, Cluster: 0x001F, HasCluster: true}, // wildcard event
		}, nil)
		if len(got) != 1 || !got[0].IsStatus || got[0].Status.Status != contract.StatusUnsupportedAccess {
			t.Fatalf("statuses %+v, want one UNSUPPORTED_ACCESS for the concrete path", got)
		}
	})
}
