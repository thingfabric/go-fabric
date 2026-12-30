// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestNewEventReports_NoReportWithoutAuth pins that the one entry of the
// event read gives no event to a subject it cannot authorize: the zero
// authorizer, a CASE subject without a Checker, and a CASE subject the
// Checker denies read none of the log's records, a wildcard and a concrete
// path alike. A concrete path is answered with UNSUPPORTED_ACCESS instead
// (no caller can leave the ACL verdict out).
func TestNewEventReports_NoReportWithoutAuth(t *testing.T) {
	t.Parallel()
	log := NewEventLog(versiontest.Profile())
	log.AppendRecord(EventRecord{Priority: EventPriorityCritical, Endpoint: 0, Cluster: 0x0028, EventID: 0x00})
	log.AppendRecord(EventRecord{Priority: EventPriorityInfo, Endpoint: 1, Cluster: 0x0006, EventID: 0x00})
	startUp := ConcreteEventPath{Endpoint: 0, HasEndpoint: true, Cluster: 0x0028, HasCluster: true, Event: 0x00, HasEvent: true}
	paths := []ConcreteEventPath{{}, startUp}
	caseSubject := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1111}

	for _, c := range []struct {
		name string
		auth EventReadAuthorizer
	}{
		{"zero authorizer", EventReadAuthorizer{Version: versiontest.Profile()}},
		{"CASE without a Checker", EventReadAuthorizer{Version: versiontest.Profile(), Subject: caseSubject}},
		{"CASE denied", EventReadAuthorizer{Version: versiontest.Profile(), Checker: denyAllEvents{}, Subject: caseSubject}},
	} {
		statuses, events := NewEventReports(context.Background(), c.auth, log, paths, nil)
		if len(events) != 0 {
			t.Errorf("%s: %d event(s) reported, want none", c.name, len(events))
		}
		if len(statuses) != 1 || !statuses[0].IsStatus || statuses[0].Status.Status != contract.StatusUnsupportedAccess || statuses[0].Path != startUp {
			t.Errorf("%s: statuses %+v, want one UNSUPPORTED_ACCESS for the concrete path", c.name, statuses)
		}
	}

	// The control: a PASE subject reads both records.
	pase := EventReadAuthorizer{Version: versiontest.Profile(), Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}
	if statuses, events := NewEventReports(context.Background(), pase, log, paths, nil); len(events) != 2 || len(statuses) != 0 {
		t.Fatalf("PASE: %d event(s), statuses %+v; want 2 and none", len(events), statuses)
	}
}

// denyAllEvents grants nothing.
type denyAllEvents struct{}

func (denyAllEvents) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusUnsupportedAccess
}
