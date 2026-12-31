// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// A cluster outside the model whose definition states its events' access.
const (
	vendorEvents    datatype.ClusterID = 0xFFF1FC31
	vendorPlain     datatype.EventID   = 0
	vendorManaged   datatype.EventID   = 1
	vendorSensitive datatype.EventID   = 2
)

func vendorEventsDefinition() *spec.Cluster {
	mandatory := schema.Conformance{Text: "M", Op: schema.ConfMandatory}
	return &spec.Cluster{ID: vendorEvents, Name: "VendorEvents", Revision: 1, Events: []spec.Event{
		{ID: vendorPlain, Name: "Plain", Conformance: mandatory},
		{ID: vendorManaged, Name: "Managed", Conformance: mandatory, Access: spec.Access{Read: datatype.PrivilegeManage}},
		{ID: vendorSensitive, Name: "Sensitive", Conformance: mandatory, Access: spec.Access{Fabric: spec.FabricSensitive}},
	}}
}

// TestEventAccessOfAVendorCluster: the events of a cluster outside the model
// are read at the privilege its definition states, a fabric-sensitive one by
// its own fabric alone, and a concrete path is answered at the same access.
// The access is the server's when it was installed: an emit asks it nothing,
// and a record keeps it once the server is gone. matter.js takes a served
// event's own limits (EventReadResponse.ts:168-187, #addConcrete, :220-225, #addConcrete, :344-352, #readAllowedEvents at
// 2fc8945be).
func TestEventAccessOfAVendorCluster(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newACLTestBridge(t, &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 1, Privilege: datatype.PrivilegeView, AuthMode: datatype.AuthModeCASE},
			{FabricIndex: 2, Privilege: datatype.PrivilegeManage, AuthMode: datatype.AuthModeCASE},
		}})
		vendor, err := specserver.New(vendorEventsDefinition(), specserver.Selection{}, specserver.Config{})
		if err != nil {
			t.Fatal(err)
		}
		srv := &countedDescription{Server: vendor}
		ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: &aclStoreFake{}})
		if err != nil {
			t.Fatal(err)
		}
		mustAttachRoot(t, b, []contract.ClusterServer{ac, srv})
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatal(err)
		}
		path := func(event datatype.EventID) im.ConcreteEventPath {
			return im.ConcreteEventPath{HasEndpoint: true, HasCluster: true, HasEvent: true, Cluster: vendorEvents, Event: event}
		}
		asked := srv.asked
		b.EmitEvent(t.Context(), 0, vendorEvents, vendorPlain, nil, contract.EventPriorityInfo)
		b.EmitEvent(t.Context(), 0, vendorEvents, vendorManaged, nil, contract.EventPriorityInfo)
		for _, fabric := range []datatype.FabricIndex{1, 2} {
			b.EmitEvent(t.Context(), 0, vendorEvents, vendorSensitive, acldef.AccessControlEntryChangedEvent{FabricIndex: fabric}, contract.EventPriorityInfo)
		}
		if srv.asked != asked {
			t.Errorf("the emits asked the server for its description %d times", srv.asked-asked)
		}

		read := func(fabric datatype.FabricIndex) (events, denied []datatype.EventID) {
			subject := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 0x1111}
			ctx := contract.WithSubject(t.Context(), subject)
			statuses, records := im.NewEventReports(ctx, b.eventReadAuthorizer(b.Dispatcher(), subject), b.EventLog(),
				[]im.ConcreteEventPath{path(vendorPlain), path(vendorManaged), path(vendorSensitive)}, nil)
			for _, r := range records {
				events = append(events, r.Path.Event)
				if r.HasFabric && r.Fabric != fabric {
					t.Errorf("fabric %d reads the fabric-sensitive record of fabric %d", fabric, r.Fabric)
				}
			}
			for _, r := range statuses {
				if r.Status.Status == contract.StatusUnsupportedAccess {
					denied = append(denied, r.Path.Event)
				}
			}
			return events, denied
		}
		check := func(when string, fabric datatype.FabricIndex, wantEvents, wantDenied int) {
			t.Helper()
			if events, denied := read(fabric); len(events) != wantEvents || len(denied) != wantDenied {
				t.Errorf("%s, fabric %d reads the events %v and is denied %v; want %d and %d", when, fabric, events, denied, wantEvents, wantDenied)
			}
		}
		check("served", 1, 2, 1) // View: Plain and its own Sensitive, not Managed
		check("served", 2, 3, 0) // Manage: all three
		if got := b.EventLog().Query(0, vendorEvents, vendorManaged, 0); len(got) != 1 || got[0].Access.ReadPrivilege != datatype.PrivilegeManage {
			t.Fatalf("records %+v, want one at Manage", got)
		}

		mustAttachRoot(t, b, []contract.ClusterServer{ac})
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatal(err)
		}
		if events, _ := read(1); len(events) != 2 {
			t.Errorf("with the server gone a View subject reads the events %v, want the two it read before", events)
		}
	})
}

// countedDescription counts the descriptions asked for.
type countedDescription struct {
	*specserver.Server
	asked int
}

func (s *countedDescription) MatterDescribe() contract.ClusterDescription {
	s.asked++
	return s.Server.MatterDescribe()
}
