// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
)

// fakeEventACL is a minimal ACLChecker for event-authorization tests. It grants
// access only to allowFabric and only when the required privilege is at most
// maxPriv (so a View-only subject is denied the Administer that AccessControl
// events require). fabricIndex==0 always passes (PASE bypass).
type fakeEventACL struct {
	allowFabric uint8
	maxPriv     datatype.Privilege
}

func (f fakeEventACL) CheckACL(_ context.Context, subject contract.Subject, _ datatype.EndpointNumber, _ datatype.ClusterID, requiredPriv datatype.Privilege) contract.Status {
	fabricIndex := subject.Fabric
	if fabricIndex == 0 {
		return contract.StatusSuccess
	}
	if fabricIndex == datatype.FabricIndex(f.allowFabric) && requiredPriv <= f.maxPriv {
		return contract.StatusSuccess
	}
	return contract.StatusUnsupportedAccess
}

var _ ACLChecker = fakeEventACL{}

// fakeACEvent stands in for cluster/core.AccessControlEntryChangedEvent — the
// im package cannot import the cluster packages (import cycle), so the
// fabric-index extraction is duck-typed against any struct that carries a
// FabricIndex field.
type fakeACEvent struct {
	FabricIndex datatype.FabricIndex
}

const (
	tstAccessControlCluster datatype.ClusterID = 0x001F
	tstOnOffCluster         datatype.ClusterID = 0x0006
	tstACEntryChangedEvent  datatype.EventID   = 0x0000
)

func acEventReport(recordFabric uint8) EventReport {
	return EventReport{
		Path: ConcreteEventPath{
			Endpoint: 0, HasEndpoint: true,
			Cluster: tstAccessControlCluster, HasCluster: true,
			Event: tstACEntryChangedEvent, HasEvent: true,
		},
		Number:   7,
		Priority: EventPriorityInfo,
		Data:     AttributeValue{Value: fakeACEvent{FabricIndex: datatype.FabricIndex(recordFabric)}},
	}
}

func plainEventReport() EventReport {
	return EventReport{
		Path: ConcreteEventPath{
			Endpoint: 1, HasEndpoint: true,
			Cluster: tstOnOffCluster, HasCluster: true,
			Event: 0x00, HasEvent: true,
		},
		Number:   8,
		Priority: EventPriorityInfo,
		Data:     AttributeValue{Value: "switch-pressed"},
	}
}

// TestAuthorizeEventReports_FabricSensitiveOwningFabricKept verifies that the
// fabric that OWNS a fabric-sensitive AccessControl event (matching record
// FabricIndex) and holds Administer receives it.
func TestAuthorizeEventReports_FabricSensitiveOwningFabricKept(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 5}, // Administer on fabric 1
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1},
	}
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{acEventReport(1)})
	if len(got) != 1 {
		t.Fatalf("owning-fabric Administer subject: want 1 event, got %d", len(got))
	}
}

// TestAuthorizeEventReports_FabricSensitiveCrossFabricDropped verifies that a
// DIFFERENT fabric — even one holding Administer — never receives another
// fabric's fabric-sensitive AccessControl event (Matter §8.4.3.2 /
// §9.10.9.1). Reproduces the cross-fabric leak the fix closes.
func TestAuthorizeEventReports_FabricSensitiveCrossFabricDropped(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 2, maxPriv: 5}, // Administer on fabric 2
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2},
	}
	// Record belongs to fabric 1; the accessing fabric is 2.
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{acEventReport(1)})
	if len(got) != 0 {
		t.Fatalf("cross-fabric fabric-sensitive event must be dropped: got %d events", len(got))
	}
}

// TestAuthorizeEventReports_NonAdministerSubjectDenied verifies that a subject
// on the owning fabric that holds only View is denied the AccessControl event
// (which requires Administer).
func TestAuthorizeEventReports_NonAdministerSubjectDenied(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 1}, // only View on fabric 1
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1},
	}
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{acEventReport(1)})
	if len(got) != 0 {
		t.Fatalf("View-only subject must be denied AccessControl events: got %d", len(got))
	}
}

// TestAuthorizeEventReports_PlainEventReturnedToAuthorized verifies that a
// non-fabric-sensitive event (OnOff switch) is returned to a View subject and
// is NOT subject to the fabric-sensitive record drop.
func TestAuthorizeEventReports_PlainEventReturnedToAuthorized(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 1}, // View on fabric 1
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1},
	}
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{plainEventReport()})
	if len(got) != 1 {
		t.Fatalf("plain event to View subject: want 1, got %d", len(got))
	}
}

// TestAuthorizeEventReports_PASEBypass verifies that a PASE session before
// AddNOC passes the ACL gate — the plain event is disclosed — but reads no
// fabric-sensitive record of another fabric: its accessing fabric is 0
// (matter.js EventReadResponse.ts:79, :344-352; review II, R2-P4-imread-01).
// Fabric 0 alone is no grant (review 2026-11 W2-sec-03; matter.js
// FabricAccessControl.ts:189-191 keys the implicit grant on the PASE auth
// mode).
func TestAuthorizeEventReports_PASEBypass(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 5},
		Subject: contract.Subject{AuthMode: datatype.AuthModePASE},
	}
	in := []EventReport{acEventReport(1), plainEventReport()}
	got := AuthorizeEventReports(context.Background(), auth, in)
	if len(got) != 1 || got[0].Path.Cluster != tstOnOffCluster {
		t.Fatalf("PASE without a fabric: want the plain event only, got %+v", got)
	}
	auth.Subject.AuthMode = datatype.AuthModeCASE
	if got := AuthorizeEventReports(context.Background(), auth, in); len(got) != 0 {
		t.Fatalf("fabric 0 without PASE: want no events, got %d", len(got))
	}
}

// TestAuthorizeEventReports_NilCheckerDenies verifies that a nil ACLChecker
// grants a session that is not PASE no event, as a dispatcher without an
// ACLChecker denies its reads (review II, R2-P6-sec-0560, owner decision
// 136; Fable's read of sub round 1, B-1).
func TestAuthorizeEventReports_NilCheckerDenies(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{Checker: nil, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}}
	in := []EventReport{acEventReport(1), plainEventReport()}
	got := AuthorizeEventReports(context.Background(), auth, in)
	if len(got) != 0 {
		t.Fatalf("nil checker: want no events, got %d", len(got))
	}
}

// TestAuthorizeEventReports_FabricSensitiveUnknownFabricFailsClosed verifies
// that a fabric-sensitive event whose payload exposes no FabricIndex is dropped
// (fail closed) — the record's fabric cannot be positively matched.
func TestAuthorizeEventReports_FabricSensitiveUnknownFabricFailsClosed(t *testing.T) {
	t.Parallel()
	ev := acEventReport(1)
	ev.Data = AttributeValue{Value: "no-fabric-index-here"} // payload lacks FabricIndex
	auth := EventReadAuthorizer{
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 5},
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1},
	}
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{ev})
	if len(got) != 0 {
		t.Fatalf("fabric-sensitive event with undeterminable fabric must fail closed: got %d", len(got))
	}
}

// TestEventPayloadFabricIndex covers the duck-typed FabricIndex extraction.
func TestEventPayloadFabricIndex(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload any
		want    uint8
		ok      bool
	}{
		{"struct value", fakeACEvent{FabricIndex: 3}, 3, true},
		{"struct pointer", &fakeACEvent{FabricIndex: 4}, 4, true},
		{"nil", nil, 0, false},
		{"nil pointer", (*fakeACEvent)(nil), 0, false},
		{"no field", struct{ X int }{X: 5}, 0, false},
		{"non-struct", "str", 0, false},
		// A FabricIndex no fabric can have is none, never its low byte
		// (review II, R2-P6-sec-0511).
		{"wider than a fabric index", struct{ FabricIndex uint16 }{FabricIndex: 0x101}, 0, false},
		{"wide field, a fabric's value", struct{ FabricIndex uint16 }{FabricIndex: 7}, 7, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := eventPayloadFabricIndex(tc.payload)
			if ok != tc.ok || got != datatype.FabricIndex(tc.want) {
				t.Fatalf("eventPayloadFabricIndex(%v) = (%d,%v), want (%d,%v)", tc.payload, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestAuthorizeEventReports_AdoptedPASESessionKeepsAdminister verifies that a
// PASE session AddNOC adopted onto fabric 2 (FabricIndex != 0, PASE set —
// either on the authorizer or stamped into ctx) keeps the commissioning
// channel's implicit Administer grant: the AccessControl event of fabric 2
// and the plain event are disclosed although the ACL grants nothing on
// fabric 2. The AccessControl event of fabric 1 is not: the fabric-sensitive
// filter compares with the adopted fabric (matter.js EventReadResponse.ts:79,
// :344-352 at effbe2151; review II, R2-P4-imread-01). The CASE negative control (same
// fabric, no PASE marker) is denied.
func TestAuthorizeEventReports_AdoptedPASESessionKeepsAdminister(t *testing.T) {
	t.Parallel()
	in := []EventReport{acEventReport(1), acEventReport(2), plainEventReport()}
	checker := fakeEventACL{allowFabric: 1, maxPriv: 5} // nothing on fabric 2
	ownRecords := func(got []EventReport) bool {
		for _, ev := range got {
			if ev.Path.Cluster == tstAccessControlCluster && ev.Data.Value.(fakeACEvent).FabricIndex != 2 {
				return false
			}
		}
		return len(got) == 2
	}

	got := AuthorizeEventReports(context.Background(), EventReadAuthorizer{Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}}, in)
	if !ownRecords(got) {
		t.Fatalf("adopted PASE (authorizer flag): want fabric 2's AccessControl event and the plain event, got %+v", got)
	}
	got = AuthorizeEventReports(context.Background(), EventReadAuthorizer{Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}}, in)
	if len(got) != 0 {
		t.Fatalf("CASE on fabric 2 without grant (negative control): want 0 events, got %d", len(got))
	}
}
