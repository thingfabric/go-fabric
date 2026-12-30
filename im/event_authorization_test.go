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

// fakeACEvent stands in for cluster/spec/accesscontrol.AccessControlEntryChangedEvent: the
// im package cannot import the cluster packages (import cycle).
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
		Fabric:   datatype.FabricIndex(recordFabric), HasFabric: true,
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
		Version: versiontest.Profile(),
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
// §9.10.9.1). It fails when the record reaches another fabric.
func TestAuthorizeEventReports_FabricSensitiveCrossFabricDropped(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Version: versiontest.Profile(),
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
		Version: versiontest.Profile(),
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
		Version: versiontest.Profile(),
		Checker: fakeEventACL{allowFabric: 1, maxPriv: 1}, // View on fabric 1
		Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1},
	}
	got := AuthorizeEventReports(context.Background(), auth, []EventReport{plainEventReport()})
	if len(got) != 1 {
		t.Fatalf("plain event to View subject: want 1, got %d", len(got))
	}
}

// TestAuthorizeEventReports_ForeignEventDropped: a record of an event only
// another Matter version has — a log filled at 1.7 and read at 1.6 — goes to
// nobody, whatever the session; at its own version it does.
func TestAuthorizeEventReports_ForeignEventDropped(t *testing.T) {
	t.Parallel()
	const energyManagement, rangeAdjustStart = 0x0098, 4
	foreign := plainEventReport()
	foreign.Path.Cluster, foreign.Path.Event = energyManagement, rangeAdjustStart
	for p, want := range map[*schema.VersionProfile]int{versiontest.Profile(): 1, versiontest.NextProfile(): 2} {
		for _, mode := range []datatype.AuthMode{datatype.AuthModePASE, datatype.AuthModeCASE} {
			auth := EventReadAuthorizer{Version: p, Checker: fakeEventACL{allowFabric: 1, maxPriv: 5}, Subject: contract.Subject{AuthMode: mode, Fabric: 1}}
			if got := AuthorizeEventReports(t.Context(), auth, []EventReport{foreign, plainEventReport()}); len(got) != want {
				t.Errorf("at %s, auth mode %v: %d events, want %d", p.Line(), mode, len(got), want)
			}
		}
	}
}

// TestAuthorizeEventReports_PASEBypass verifies that a PASE session before
// AddNOC passes the ACL gate — the plain event is disclosed — but reads no
// fabric-sensitive record of another fabric: its accessing fabric is 0
// (matter.js EventReadResponse.ts:79, :344-352). Fabric 0 alone is no grant
// (matter.js FabricAccessControl.ts:189-191 keys the implicit grant on the
// PASE auth mode).
func TestAuthorizeEventReports_PASEBypass(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{
		Version: versiontest.Profile(),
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
// ACLChecker denies its reads.
func TestAuthorizeEventReports_NilCheckerDenies(t *testing.T) {
	t.Parallel()
	auth := EventReadAuthorizer{Version: versiontest.Profile(), Checker: nil, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}}
	in := []EventReport{acEventReport(1), plainEventReport()}
	got := AuthorizeEventReports(context.Background(), auth, in)
	if len(got) != 0 {
		t.Fatalf("nil checker: want no events, got %d", len(got))
	}
}

// TestAuthorizeEventReports_FabricSensitiveUnknownFabricFailsClosed: a
// fabric-sensitive event without an owner is nobody's, whatever its payload
// says: not the fabric's its payload names, and not a PASE session's on
// fabric 0 — also when its owner reads as fabric 0.
func TestAuthorizeEventReports_FabricSensitiveUnknownFabricFailsClosed(t *testing.T) {
	t.Parallel()
	unowned, zero := acEventReport(1), acEventReport(0)
	unowned.Fabric, unowned.HasFabric = 0, false
	for _, subject := range []contract.Subject{
		{AuthMode: datatype.AuthModeCASE, Fabric: 1},
		{AuthMode: datatype.AuthModePASE, Fabric: 1},
		{AuthMode: datatype.AuthModePASE},
	} {
		auth := EventReadAuthorizer{Version: versiontest.Profile(), Checker: fakeEventACL{allowFabric: 1, maxPriv: 5}, Subject: subject}
		if got := AuthorizeEventReports(context.Background(), auth, []EventReport{unowned, zero}); len(got) != 0 {
			t.Errorf("%v on fabric %d reads %d events that belong to no fabric", subject.AuthMode, subject.Fabric, len(got))
		}
	}
}

// TestAuthorizeEventReports_AdoptedPASESessionKeepsAdminister verifies that a
// PASE session AddNOC adopted onto fabric 2 (FabricIndex != 0, PASE set —
// either on the authorizer or stamped into ctx) keeps the commissioning
// channel's implicit Administer grant: the AccessControl event of fabric 2
// and the plain event are disclosed although the ACL grants nothing on
// fabric 2. The AccessControl event of fabric 1 is not: the fabric-sensitive
// filter compares with the adopted fabric (matter.js EventReadResponse.ts:79,
// :344-352 at 2fc8945be). The CASE negative control (same fabric, no PASE marker) is
// denied.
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

	got := AuthorizeEventReports(context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}}, in)
	if !ownRecords(got) {
		t.Fatalf("adopted PASE (authorizer flag): want fabric 2's AccessControl event and the plain event, got %+v", got)
	}
	got = AuthorizeEventReports(context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}}, in)
	if len(got) != 0 {
		t.Fatalf("CASE on fabric 2 without grant (negative control): want 0 events, got %d", len(got))
	}
}
