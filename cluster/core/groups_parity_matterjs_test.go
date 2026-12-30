// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

// Behavioural parity for the Groups cluster against matter.js HEAD
// packages/node/src/behaviors/groups/GroupsServer.ts and the group table
// it keeps in GroupKeyManagementServer (addEndpointForGroup /
// removeEndpoint). The cases name the matter.js functions
// they pin; the last reads the GroupTable attribute.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	mstore "thingfabric.dev/go-fabric/store"
)

// groupsFixture is fabric 1 with a GroupKeyManagement server and the
// Groups servers of endpoints 3 and 4, sharing one group manager.
type groupsFixture struct {
	ctx      context.Context
	store    *fakeStore
	gkm      *core.GroupKeyManagement
	mgr      *groups.Manager
	ep3, ep4 *core.Groups
	identify uint16
}

func newGroupsFixture(t *testing.T, maxGroups uint16) *groupsFixture {
	t.Helper()
	fs := newFakeStore()
	if _, err := fs.AddFabric(context.Background(), mstore.FabricRecord{FabricID: 0x0FAB, CompressedID: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}); err != nil {
		t.Fatal(err)
	}
	mgr, err := groups.NewManager(fs, nil)
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fs, MaxGroupsPerFabric: maxGroups, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	f := &groupsFixture{ctx: contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), store: fs, gkm: gkm, mgr: mgr}
	if f.ep3, err = core.NewGroups(core.GroupsConfig{Version: versiontest.Profile(), Endpoint: 3, Manager: mgr, IdentifyTime: func(_ context.Context) uint16 { return f.identify }}); err != nil {
		t.Fatal(err)
	}
	if f.ep4, err = core.NewGroups(core.GroupsConfig{Version: versiontest.Profile(), Endpoint: 4, Manager: mgr}); err != nil {
		t.Fatal(err)
	}
	// Key set 0x10 and a GroupKeyMap binding groups 1..5 to it.
	if _, err := gkm.MatterInvoke(f.ctx, 0x00, keySetWrite(keySet{
		GroupKeySetID: 0x10, EpochKey0: make([]byte, 16), EpochStartTime0: 1,
	})); err != nil {
		t.Fatal(err)
	}
	mapped := uint16(5)
	if maxGroups != 0 && maxGroups < mapped {
		mapped = maxGroups
	}
	f.mapGroups(t, 1, mapped)
	return f
}

// mapGroups writes a GroupKeyMap binding groups first..last to key set 0x10.
func (f *groupsFixture) mapGroups(t *testing.T, first, last uint16) {
	t.Helper()
	var keyMap []gkmdef.GroupKeyMapStruct
	for gid := first; gid <= last; gid++ {
		keyMap = append(keyMap, gkmdef.GroupKeyMapStruct{GroupId: datatype.GroupID(gid), GroupKeySetId: 0x10})
	}
	if _, err := f.gkm.MatterWrite(f.ctx, 0x0000, keyMap); err != nil {
		t.Fatal(err)
	}
}

func (f *groupsFixture) invoke(t *testing.T, srv *core.Groups, cmd datatype.CommandID, fields any) (any, contract.Status) {
	t.Helper()
	resp, err := srv.MatterInvoke(f.ctx, cmd, fields)
	if err == nil {
		return resp, contract.StatusSuccess
	}
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		return nil, contract.StatusFailure
	}
	return resp, sce.MatterStatusCode()
}

func (f *groupsFixture) addGroup(t *testing.T, srv *core.Groups, gid uint16, name string) contract.Status {
	t.Helper()
	resp, status := f.invoke(t, srv, 0x00, groupsdef.AddGroupRequest{GroupId: datatype.GroupID(gid), GroupName: name})
	if status != contract.StatusSuccess {
		t.Fatalf("AddGroup(%d) failed: %v", gid, status)
	}
	r := resp.(groupsdef.AddGroupResponse)
	if r.GroupId != datatype.GroupID(gid) {
		t.Fatalf("AddGroupResponse.GroupId = %d, want %d", r.GroupId, gid)
	}
	return r.Status
}

func TestGroupsParityMatterJS(t *testing.T) {
	t.Parallel()

	t.Run("initialize: NameSupport and FeatureMap advertise GroupNames", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		if v, _ := f.ep3.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v != uint8(0x80) {
			t.Errorf("NameSupport = %v, want 0x80", v)
		}
		if v, _ := f.ep3.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap); v != uint32(1) {
			t.Errorf("FeatureMap = %v, want 1", v)
		}
		if v, _ := f.ep3.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); v != uint16(4) {
			t.Errorf("ClusterRevision = %v, want 4 (groups.element.ts)", v)
		}
	})

	t.Run("addGroup", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		if got := f.addGroup(t, f.ep3, 0, "x"); got != contract.StatusConstraintError {
			t.Errorf("GroupId 0: %v, want ConstraintError", got)
		}
		if got := f.addGroup(t, f.ep3, 1, strings.Repeat("n", 17)); got != contract.StatusConstraintError {
			t.Errorf("17-character name: %v, want ConstraintError", got)
		}
		// The bound counts UTF-8 bytes (GroupsServer.ts:101 at 2fc8945be,
		// #4995): 16 × "ü" is 32 bytes, 8 × "ü" the 16 allowed.
		if got := f.addGroup(t, f.ep3, 1, strings.Repeat("ü", 16)); got != contract.StatusConstraintError {
			t.Errorf("16 characters in 32 bytes: %v, want ConstraintError", got)
		}
		if got := f.addGroup(t, f.ep3, 1, strings.Repeat("ü", 8)); got != contract.StatusSuccess {
			t.Errorf("8 characters in 16 bytes: %v, want Success", got)
		}
		if got := f.addGroup(t, f.ep3, 0x0700, "unmapped"); got != contract.StatusUnsupportedAccess {
			t.Errorf("group without a GroupKeyMap entry: %v, want UnsupportedAccess", got)
		}
	})

	t.Run("addEndpointForGroup: maxGroupsPerFabric", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 2)
		for _, gid := range []uint16{1, 2} {
			if got := f.addGroup(t, f.ep3, gid, ""); got != contract.StatusSuccess {
				t.Fatalf("group %d: %v", gid, got)
			}
		}
		// The key map may move on while the table still holds two groups;
		// the table's own cap is what AddGroup then hits.
		f.mapGroups(t, 2, 3)
		if got := f.addGroup(t, f.ep3, 3, ""); got != contract.StatusResourceExhausted {
			t.Errorf("third group at cap 2: %v, want ResourceExhausted", got)
		}
		if got := f.addGroup(t, f.ep4, 2, ""); got != contract.StatusSuccess {
			t.Errorf("existing group from another endpoint at the cap: %v, want Success", got)
		}
	})

	t.Run("viewGroup", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		f.addGroup(t, f.ep3, 1, "Kitchen")
		resp, _ := f.invoke(t, f.ep3, 0x01, groupsdef.ViewGroupRequest{GroupId: 1})
		if r := resp.(groupsdef.ViewGroupResponse); r.Status != contract.StatusSuccess || r.GroupName != "Kitchen" {
			t.Errorf("ViewGroup = %+v", r)
		}
		resp, _ = f.invoke(t, f.ep4, 0x01, groupsdef.ViewGroupRequest{GroupId: 1})
		if r := resp.(groupsdef.ViewGroupResponse); r.Status != contract.StatusNotFound || r.GroupName != "" {
			t.Errorf("ViewGroup on a non-member endpoint = %+v, want NotFound", r)
		}
		resp, _ = f.invoke(t, f.ep3, 0x01, groupsdef.ViewGroupRequest{GroupId: 0})
		if r := resp.(groupsdef.ViewGroupResponse); r.Status != contract.StatusConstraintError {
			t.Errorf("ViewGroup(0) = %+v, want ConstraintError", r)
		}
	})

	t.Run("getGroupMembership", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		f.addGroup(t, f.ep3, 2, "")
		f.addGroup(t, f.ep3, 1, "")
		f.addGroup(t, f.ep4, 3, "")
		resp, _ := f.invoke(t, f.ep3, 0x02, groupsdef.GetGroupMembershipRequest{})
		r := resp.(groupsdef.GetGroupMembershipResponse)
		if r.Capacity.Value != 0xFE-2 || !slices.Equal(r.GroupList, []datatype.GroupID{1, 2}) {
			t.Errorf("all groups = %+v, want capacity 0xFC and [1 2]", r)
		}
		resp, _ = f.invoke(t, f.ep3, 0x02, groupsdef.GetGroupMembershipRequest{GroupList: []datatype.GroupID{3, 2, 9}})
		if r := resp.(groupsdef.GetGroupMembershipResponse); !slices.Equal(r.GroupList, []datatype.GroupID{2}) || r.Capacity.Value != 0xFC {
			t.Errorf("filtered = %+v, want [2]", r)
		}
		if _, status := f.invoke(t, f.ep3, 0x02, groupsdef.GetGroupMembershipRequest{GroupList: []datatype.GroupID{0}}); status != contract.StatusConstraintError {
			t.Errorf("GroupList entry 0: %v, want ConstraintError (all[min 1])", status)
		}
	})

	t.Run("removeGroup and removeAllGroups", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		f.addGroup(t, f.ep3, 1, "")
		f.addGroup(t, f.ep3, 2, "")
		f.addGroup(t, f.ep4, 2, "")
		resp, _ := f.invoke(t, f.ep3, 0x03, groupsdef.RemoveGroupRequest{GroupId: 1})
		if r := resp.(groupsdef.RemoveGroupResponse); r.Status != contract.StatusSuccess || r.GroupId != 1 {
			t.Errorf("RemoveGroup = %+v", r)
		}
		resp, _ = f.invoke(t, f.ep3, 0x03, groupsdef.RemoveGroupRequest{GroupId: 1})
		if r := resp.(groupsdef.RemoveGroupResponse); r.Status != contract.StatusNotFound {
			t.Errorf("RemoveGroup again = %+v, want NotFound", r)
		}
		resp, _ = f.invoke(t, f.ep3, 0x03, groupsdef.RemoveGroupRequest{GroupId: 0})
		if r := resp.(groupsdef.RemoveGroupResponse); r.Status != contract.StatusConstraintError {
			t.Errorf("RemoveGroup(0) = %+v, want ConstraintError", r)
		}
		if _, status := f.invoke(t, f.ep3, 0x04, nil); status != contract.StatusSuccess {
			t.Fatalf("RemoveAllGroups: %v", status)
		}
		table, _ := f.gkm.MatterRead(f.ctx, 0x0001)
		got := table.([]gkmdef.GroupInfoMapStruct)
		if len(got) != 1 || got[0].GroupId != 2 || !slices.Equal(got[0].Endpoints, []datatype.EndpointNumber{4}) {
			t.Errorf("GroupTable after RemoveAllGroups on ep 3 = %+v, want only group 2 on ep 4", got)
		}
	})

	t.Run("addGroupIfIdentifying", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		if _, status := f.invoke(t, f.ep3, 0x05, groupsdef.AddGroupIfIdentifyingRequest{GroupId: 1}); status != contract.StatusSuccess {
			t.Fatalf("not identifying: %v, want Success", status)
		}
		if table, _ := f.mgr.GroupTable(f.ctx, 1); len(table) != 0 {
			t.Fatalf("a group was added while not identifying: %+v", table)
		}
		f.identify = 10
		if _, status := f.invoke(t, f.ep3, 0x05, groupsdef.AddGroupIfIdentifyingRequest{GroupId: 1, GroupName: "id"}); status != contract.StatusSuccess {
			t.Fatalf("identifying: %v", status)
		}
		if table, _ := f.mgr.GroupTable(f.ctx, 1); len(table) != 1 || table[0].GroupName == nil || *table[0].GroupName != "id" {
			t.Fatalf("group not added while identifying: %+v", table)
		}
		if _, status := f.invoke(t, f.ep3, 0x05, groupsdef.AddGroupIfIdentifyingRequest{GroupId: 0x0700}); status != contract.StatusUnsupportedAccess {
			t.Errorf("identifying, unmapped group: %v, want the AddGroup status UnsupportedAccess", status)
		}
	})

	t.Run("GroupKeyManagement.GroupTable reflects membership", func(t *testing.T) {
		t.Parallel()
		f := newGroupsFixture(t, 0)
		before := f.gkm.MatterDataVersion()
		f.addGroup(t, f.ep3, 1, "Kitchen")
		f.addGroup(t, f.ep4, 1, "Kitchen")
		if f.gkm.MatterDataVersion() == before {
			t.Error("GroupTable change left the GroupKeyManagement DataVersion unchanged")
		}
		table, _ := f.gkm.MatterRead(f.ctx, 0x0001)
		got := table.([]gkmdef.GroupInfoMapStruct)
		if len(got) != 1 || got[0].GroupName == nil || *got[0].GroupName != "Kitchen" || !slices.Equal(got[0].Endpoints, []datatype.EndpointNumber{3, 4}) || got[0].FabricIndex != 1 {
			t.Errorf("GroupTable = %+v", got)
		}
		// Another fabric sees nothing.
		other := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
		if v, ok := f.gkm.MatterRead(other, 0x0001); ok && len(v.([]gkmdef.GroupInfoMapStruct)) != 0 {
			t.Errorf("fabric 2 sees fabric 1's groups: %+v", v)
		}
	})
}

func TestGroupsCommandsNeedAFabric(t *testing.T) {
	t.Parallel()
	f := newGroupsFixture(t, 0)
	_, err := f.ep3.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x00, groupsdef.AddGroupRequest{GroupId: 1})
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusUnsupportedAccess {
		t.Fatalf("command without a fabric: %v, want UnsupportedAccess", err)
	}
}

func TestGroupsRejectsWrongFieldsAndUnknownCommands(t *testing.T) {
	t.Parallel()
	f := newGroupsFixture(t, 0)
	for _, cmd := range []uint32{0x00, 0x01, 0x02, 0x03, 0x05} {
		if _, status := f.invoke(t, f.ep3, datatype.CommandID(cmd), map[uint8]any{}); status != contract.StatusInvalidCommand {
			t.Errorf("command 0x%02X with the wrong fields: %v, want InvalidCommand", cmd, status)
		}
	}
	if _, status := f.invoke(t, f.ep3, 0x09, nil); status != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v, want UnsupportedCommand", status)
	}
	if _, err := f.ep3.MatterWrite(f.ctx, 0x0000, uint8(0)); err == nil {
		t.Error("NameSupport accepted a write")
	}
	if _, err := core.NewGroups(core.GroupsConfig{Version: versiontest.Profile(), Endpoint: 3}); err == nil {
		t.Error("NewGroups without a manager succeeded")
	}
}

func TestGroupsServerSurface(t *testing.T) {
	t.Parallel()
	f := newGroupsFixture(t, 0)
	s := f.ep3
	if s.MatterDescribe().ID != groupsdef.ClusterID {
		t.Fatal("cluster id")
	}
	if !slices.Equal(s.MatterDescribe().AcceptedCommands, []datatype.CommandID{0, 1, 2, 3, 4, 5}) || !slices.Equal(s.MatterDescribe().GeneratedCommands, []datatype.CommandID{0, 1, 2, 3}) {
		t.Fatal("command lists")
	}
	for cmd, want := range map[uint32]datatype.Privilege{0: 4, 1: 3, 2: 3, 3: 4, 4: 4, 5: 4} {
		if got := max(datatype.PrivilegeOperate, s.MatterDescribe().InvokePrivilege[datatype.CommandID(cmd)]); got != want {
			t.Errorf("MinInvokePrivilege(0x%02X) = %d, want %d (groups.element.ts access)", cmd, got, want)
		}
	}
	if !slices.Equal(s.MatterDescribe().Reportable, []datatype.AttributeID{0}) || !slices.Equal(s.MatterDescribe().Attributes, []datatype.AttributeID{0}) {
		t.Fatal("attribute lists")
	}
	for _, attr := range []datatype.AttributeID{spec.AttrAcceptedCommandList, spec.AttrGeneratedCommandList, spec.AttrAttributeList} {
		if _, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr); !ok {
			t.Errorf("global 0x%04X not served", attr)
		}
	}
	if _, ok := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0042); ok {
		t.Error("unknown attribute served")
	}
}
