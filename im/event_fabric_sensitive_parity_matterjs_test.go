// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

// A fabric-sensitive event record is disclosed only to the fabric that owns
// it, whatever the session's auth mode: the filter compares the record's
// FabricIndex with the accessing fabric (0 on a session without one), and a
// PASE session's implicit Administer grant lifts only the ACL gate. matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:79 and :344-352
// at 2fc8945be (#readAllowedEvents); the cases port
// packages/node/test/node/EventReadResponseTest.ts:142-168 ("filters
// fabric-sensitive concrete event not owned by the accessing fabric") and
// :172-219 ("reads fabric-sensitive concrete event owned by the accessing
// fabric"). matter.js runs both for FabricFiltered true and false;
// AuthorizeEventReports takes no FabricFiltered input, so the drop is
// independent of it by construction.

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
)

// fakeMessageCompleteEvent stands in for Messages.MessageCompleteEvent
// (access "S V").
type fakeMessageCompleteEvent struct {
	MessageID                []byte
	FutureMessagesPreference uint8
	FabricIndex              datatype.FabricIndex
}

const (
	tstMessagesCluster        datatype.ClusterID = 0x0097
	tstMessageCompleteEventID datatype.EventID   = 0x0002
)

func messageCompleteReport(recordFabric uint8) EventReport {
	return EventReport{
		Path: ConcreteEventPath{
			Endpoint: 0, HasEndpoint: true,
			Cluster: tstMessagesCluster, HasCluster: true,
			Event: tstMessageCompleteEventID, HasEvent: true,
		},
		Number:   3,
		Priority: EventPriorityInfo,
		Data: AttributeValue{Value: fakeMessageCompleteEvent{
			MessageID:   []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0x00, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff},
			FabricIndex: datatype.FabricIndex(recordFabric),
		}},
		Fabric: datatype.FabricIndex(recordFabric), HasFabric: true,
	}
}

func TestEventReadParity_FabricSensitiveFilteredToAccessingFabric(t *testing.T) {
	t.Parallel()
	// The ACL grants fabric 5 everything and any other fabric nothing. A
	// CASE session reads on the ACL, a PASE session on its implicit grant.
	checker := fakeEventACL{allowFabric: 5, maxPriv: 5}
	cases := []struct {
		name string
		ctx  context.Context
		auth EventReadAuthorizer
		want int
	}{
		// EventReadResponseTest.ts:142-168: the session is on NO_FABRIC with
		// Administer — here the PASE session before AddNOC.
		{"PASE without a fabric: the record of fabric 5 is not disclosed", context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModePASE}}, 0},
		{"PASE marked in ctx only, without a fabric", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker}, 0},
		{"PASE adopted onto fabric 2: the record of fabric 5 is not disclosed", context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}}, 0},
		// EventReadResponseTest.ts:172-219: the accessing fabric owns the record.
		{"PASE adopted onto fabric 5: its own record", context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 5}}, 1},
		{"CASE on fabric 5: its own record", context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: checker, Subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 5}}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := AuthorizeEventReports(tc.ctx, tc.auth, []EventReport{messageCompleteReport(5)})
			if len(got) != tc.want {
				t.Fatalf("got %d events, want %d", len(got), tc.want)
			}
		})
	}
}
