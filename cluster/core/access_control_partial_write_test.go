// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// aclChanges records the change types AccessControl reports.
type aclChanges struct{ types []acldef.ChangeTypeEnum }

func (c *aclChanges) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.EventID, payload any, _ contract.EventPriority) {
	if e, ok := payload.(acldef.AccessControlEntryChangedEvent); ok {
		c.types = append(c.types, e.ChangeType)
	}
}

// TestACLChunkedWriteLeavesPartialList holds what an administrator's list
// write that arrives in elements leaves when one of them is refused: each
// element is stored and reported as it comes, so the emptied list and the
// entries before the refused one stay, and the write goes on after it.
func TestACLChunkedWriteLeavesPartialList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := memstore.New()
	fabric, err := st.AddFabric(ctx, newFabricForTest(1))
	if err != nil {
		t.Fatal(err)
	}
	ac, err := core.NewAccessControl(ctx, core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
	if err != nil {
		t.Fatal(err)
	}
	entry := func(privilege acldef.AccessControlEntryPrivilegeEnum, node uint64) acldef.AccessControlEntryStruct {
		return acldef.AccessControlEntryStruct{Privilege: privilege, AuthMode: acldef.AccessControlEntryAuthModeCase, Subjects: spec.ValueOf([]uint64{node}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct]()}
	}
	writer := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 1})
	if _, err := ac.MatterWrite(writer, acldef.AttrAcl, []acldef.AccessControlEntryStruct{entry(acldef.AccessControlEntryPrivilegeAdminister, 1), entry(acldef.AccessControlEntryPrivilegeView, 2)}); err != nil {
		t.Fatal(err)
	}
	seen := &aclChanges{}
	ac.SetMatterEventEmitter(seen)
	root := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 0, DeviceType: 0x0016}
	root.PublishClusterServers([]contract.ClusterServer{ac})
	d := endpoint.NewTopologyDispatcher(&endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{root}})
	d.SetACLLister(endpoint.UnenforcedACL{})
	list := im.ConcreteAttributePath{Endpoint: 0, Cluster: acldef.ClusterID, Attribute: acldef.AttrAcl, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	item := list
	item.HasListIndex, item.ListAppend = true, true
	one := func(e acldef.AccessControlEntryStruct) im.AttributeValue {
		return im.AttributeValue{Value: []acldef.AccessControlEntryStruct{e}}
	}
	resp := im.HandleWrite(writer, d, contract.SubjectOf(writer), im.WriteRequest{Writes: []im.AttributeWrite{
		{Path: list, Value: im.AttributeValue{Value: []acldef.AccessControlEntryStruct{}}},
		{Path: item, Value: one(entry(acldef.AccessControlEntryPrivilegeAdminister, 1))},
		{Path: item, Value: one(entry(acldef.AccessControlEntryPrivilegeAdminister, 0))}, // node 0 is no operational node
		{Path: item, Value: one(entry(acldef.AccessControlEntryPrivilegeOperate, 3))},
	}}).Response
	got := make([]contract.Status, 0, len(resp.Responses))
	for _, r := range resp.Responses {
		got = append(got, r.Status.Status)
	}
	if want := []contract.Status{contract.StatusSuccess, contract.StatusSuccess, contract.StatusConstraintError, contract.StatusSuccess}; !slices.Equal(got, want) {
		t.Fatalf("the elements answered %v, want %v", got, want)
	}
	stored, err := st.ListACL(ctx, fabric)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].Subjects[0] != 1 || stored[1].Subjects[0] != 3 {
		t.Errorf("stored %+v, want the entries of nodes 1 and 3", stored)
	}
	if want := []acldef.ChangeTypeEnum{acldef.ChangeTypeRemoved, acldef.ChangeTypeRemoved, acldef.ChangeTypeAdded, acldef.ChangeTypeAdded}; !slices.Equal(seen.types, want) {
		t.Errorf("reported %v, want %v", seen.types, want)
	}
}
