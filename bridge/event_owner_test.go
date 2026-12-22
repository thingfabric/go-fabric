// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	msgdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
)

// TestFabricSensitiveEventsGoToTheirFabricAlone emits every fabric-sensitive
// event the module has a payload for, as it is recorded, and reads the log as
// each kind of session: the fabric the event belongs to sees it, whatever the
// session's auth mode; another fabric does not; and an event that belongs to
// none is nobody's, a PASE session without a fabric included.
func TestFabricSensitiveEventsGoToTheirFabricAlone(t *testing.T) {
	t.Parallel()
	const own, other = datatype.FabricIndex(2), datatype.FabricIndex(3)
	type event struct {
		cluster datatype.ClusterID
		id      datatype.EventID
		payload func(f datatype.FabricIndex) any
	}
	events := map[string]event{
		"AccessControlEntryChanged":     {acldef.ClusterID, 0, func(f datatype.FabricIndex) any { return acldef.AccessControlEntryChangedEvent{FabricIndex: f} }},
		"AccessControlExtensionChanged": {acldef.ClusterID, 1, func(f datatype.FabricIndex) any { return acldef.AccessControlExtensionChangedEvent{FabricIndex: f} }},
		"FabricRestrictionReviewUpdate": {acldef.ClusterID, 2, func(f datatype.FabricIndex) any { return acldef.FabricRestrictionReviewUpdateEvent{FabricIndex: f} }},
		"AuxiliaryAccessUpdated":        {acldef.ClusterID, 3, func(f datatype.FabricIndex) any { return acldef.AuxiliaryAccessUpdatedEvent{FabricIndex: f} }},
		"GroupcastTesting":              {gcdef.ClusterID, 0, func(f datatype.FabricIndex) any { return gcdef.GroupcastTestingEvent{FabricIndex: f} }},
		"MessageQueued":                 {msgdef.ClusterID, 0, func(f datatype.FabricIndex) any { return msgdef.MessageQueuedEvent{FabricIndex: f} }},
		"MessagePresented":              {msgdef.ClusterID, 1, func(f datatype.FabricIndex) any { return msgdef.MessagePresentedEvent{FabricIndex: f} }},
		"MessageComplete":               {msgdef.ClusterID, 2, func(f datatype.FabricIndex) any { return msgdef.MessageCompleteEvent{FabricIndex: f} }},
		"CommissioningRequestResult":    {ccdef.ClusterID, 0, func(f datatype.FabricIndex) any { return ccdef.CommissioningRequestResultEvent{FabricIndex: f} }},
		// The servers' own payloads.
		"core AccessControlEntryChanged":     {acldef.ClusterID, 0, func(f datatype.FabricIndex) any { return core.AccessControlEntryChangedEvent{FabricIndex: f} }},
		"core AccessControlExtensionChanged": {acldef.ClusterID, 1, func(f datatype.FabricIndex) any { return core.AccessControlExtensionChangedEvent{FabricIndex: f} }},
		"core AuxiliaryAccessUpdated":        {acldef.ClusterID, 3, func(f datatype.FabricIndex) any { return core.AuxiliaryAccessUpdatedEvent{FabricIndex: f} }},
		"core GroupcastTesting":              {gcdef.ClusterID, 0, func(f datatype.FabricIndex) any { return core.GroupcastTestingEvent{FabricIndex: f} }},
	}
	for name, ev := range events {
		if scope, ok := schema.EventReadScope(ev.cluster, ev.id); !ok || !scope.Sensitive {
			t.Fatalf("%s is no fabric-sensitive event", name)
		}
		for _, owner := range []datatype.FabricIndex{own, 0} {
			b := newUnstartedBridge(t)
			b.EmitEvent(context.Background(), 0, ev.cluster, ev.id, ev.payload(owner), contract.EventPriorityInfo)
			for reader, tc := range map[string]struct {
				subject contract.Subject
				sees    bool
			}{
				"its fabric over CASE":         {contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: own, FabricFiltered: true}, owner == own},
				"its fabric, unfiltered":       {contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: own}, owner == own},
				"its fabric over adopted PASE": {contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: own}, owner == own},
				"another fabric":               {contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: other}, false},
				"PASE without a fabric":        {contract.Subject{AuthMode: datatype.AuthModePASE}, false},
			} {
				_, got := im.NewEventReports(context.Background(), im.EventReadAuthorizer{Checker: grantAll{}, Subject: tc.subject}, b.eventLog,
					[]im.ConcreteEventPath{{Cluster: ev.cluster, HasCluster: true}}, nil)
				if (len(got) == 1) != tc.sees {
					t.Errorf("%s of fabric %d read by %s: %d records, visible want %v", name, owner, reader, len(got), tc.sees)
				}
			}
			dropped := b.eventLog.DropFabric(own)
			if (dropped == 1) != (owner == own) {
				t.Errorf("%s of fabric %d: %d records dropped with fabric %d", name, owner, dropped, own)
			}
		}
	}
}

// TestEventOfANilPayloadHasNoOwner emits a typed nil pointer: the event is
// recorded without a fabric instead of ending the emitting goroutine.
func TestEventOfANilPayloadHasNoOwner(t *testing.T) {
	t.Parallel()
	b := newUnstartedBridge(t)
	b.EmitEvent(context.Background(), 0, acldef.ClusterID, 0, (*acldef.AccessControlEntryChangedEvent)(nil), contract.EventPriorityInfo)
	recs := b.eventLog.Query(0, acldef.ClusterID, 0, 0)
	if len(recs) != 1 || recs[0].HasFabric {
		t.Fatalf("records %+v, want one without a fabric", recs)
	}
}

// grantAll is an access control list that grants everything.
type grantAll struct{}

func (grantAll) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}
