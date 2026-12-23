// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"encoding/hex"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// responseWire is a command's response as it goes out: the response command
// and the bytes of its fields.
func responseWire(t *testing.T, resp any) string {
	t.Helper()
	r, ok := resp.(spec.ResponsePayload)
	if !ok {
		t.Fatalf("%T is no response", resp)
	}
	enc := tlv.NewEncoder()
	r.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	cluster, cmd := r.ResponseCommand()
	return fmt.Sprintf("%02X/%02X %s", uint32(cluster), uint32(cmd), hex.EncodeToString(raw))
}

// TestSceneResponsesOnTheWire holds the bytes of every ScenesManagement
// response, a success and a refusal of each.
func TestSceneResponsesOnTheWire(t *testing.T) {
	t.Parallel()
	s, _ := newScenes(t, &sceneOnOff{on: true}, nil)
	pairs := []scenesdef.AttributeValuePairStruct{{AttributeId: 0, ValueUnsigned8: new(uint8(1))}}
	sets := []scenesdef.ExtensionFieldSetStruct{{ClusterId: 6, AttributeValueList: pairs}}
	for _, tc := range []struct {
		name string
		cmd  datatype.CommandID
		req  any
		want string
	}{
		{"add", scenesdef.CmdAddScene, scenesdef.AddSceneRequest{GroupId: 0x0101, SceneId: 1, TransitionTime: 300, SceneName: "Evening", ExtensionFieldSetStructs: sets}, "62/00 152400002501010124020118"},
		{"add to an unknown group", scenesdef.CmdAddScene, scenesdef.AddSceneRequest{GroupId: 7, SceneId: 1}, "62/00 1524008524010724020118"},
		{"add with a value of another width", scenesdef.CmdAddScene, scenesdef.AddSceneRequest{SceneId: 2, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{ClusterId: 6, AttributeValueList: []scenesdef.AttributeValuePairStruct{{ValueUnsigned16: new(uint16(1))}}}}}, "62/00 1524008524010024020218"},
		{"add with two values", scenesdef.CmdAddScene, scenesdef.AddSceneRequest{SceneId: 2, ExtensionFieldSetStructs: []scenesdef.ExtensionFieldSetStruct{{ClusterId: 6, AttributeValueList: []scenesdef.AttributeValuePairStruct{{ValueUnsigned8: new(uint8(1)), ValueSigned64: new(int64(1))}}}}}, "62/00 1524008524010024020218"},
		{"view", scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 1}, "62/01 152400002501010124020125032c012c04074576656e696e673605152400063601152400002401011818181818"},
		{"view a scene there is not", scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{GroupId: 0x0101, SceneId: 9}, "62/01 1524008b2501010124020918"},
		{"store", scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 3}, "62/04 1524000024010024020318"},
		{"view the stored one", scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{SceneId: 3}, "62/01 152400002401002402032403002c04003605152400063601152400002401011818181818"},
		{"add without values", scenesdef.CmdAddScene, scenesdef.AddSceneRequest{SceneId: 4}, "62/00 1524000024010024020418"},
		{"view it", scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{SceneId: 4}, "62/01 152400002401002402042403002c040036051818"},
		{"membership", scenesdef.CmdGetSceneMembership, scenesdef.GetSceneMembershipRequest{GroupId: 0}, "62/06 1524000024013c2402003603040304041818"},
		{"membership of an unknown group", scenesdef.CmdGetSceneMembership, scenesdef.GetSceneMembershipRequest{GroupId: 7}, "62/06 15240085340124020718"},
		{"copy", scenesdef.CmdCopyScene, scenesdef.CopySceneRequest{GroupIdentifierFrom: 0x0101, SceneIdentifierFrom: 1, SceneIdentifierTo: 5}, "62/40 152400002501010124020118"},
		{"copy one there is not", scenesdef.CmdCopyScene, scenesdef.CopySceneRequest{SceneIdentifierFrom: 99, SceneIdentifierTo: 5}, "62/40 1524008b24010024026318"},
		{"remove", scenesdef.CmdRemoveScene, scenesdef.RemoveSceneRequest{SceneId: 3}, "62/02 1524000024010024020318"},
		{"remove it again", scenesdef.CmdRemoveScene, scenesdef.RemoveSceneRequest{SceneId: 3}, "62/02 1524008b24010024020318"},
		{"remove all", scenesdef.CmdRemoveAllScenes, scenesdef.RemoveAllScenesRequest{GroupId: 0x0101}, "62/03 152400002501010118"},
		{"membership of an empty group", scenesdef.CmdGetSceneMembership, scenesdef.GetSceneMembershipRequest{GroupId: 0x0101}, "62/06 1524000024013d2502010136031818"},
		{"remove all of an unknown group", scenesdef.CmdRemoveAllScenes, scenesdef.RemoveAllScenesRequest{GroupId: 7}, "62/03 1524008524010718"},
	} {
		if got := responseWire(t, invoke(t, s, tc.cmd, tc.req)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestGroupResponsesOnTheWire holds the bytes of the Groups responses and of
// Groupcast's LeaveGroupResponse.
func TestGroupResponsesOnTheWire(t *testing.T) {
	t.Parallel()
	admin := as(1, 5)
	f := newGCFixture(t, 1)
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 1, Endpoints: []datatype.EndpointNumber{3, 4}, KeySetId: 1, Key: new(testKey), UseAuxiliaryAcl: boolp(true)})
	f.join(admin, t, groupcastdef.JoinGroupRequest{GroupId: 2, Endpoints: []datatype.EndpointNumber{5}, KeySetId: 1})
	groupsCmd := func(cmd datatype.CommandID, req any) any {
		resp, err := f.ep3.MatterInvoke(admin, cmd, req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	groupcastCmd := func(cmd datatype.CommandID, req any) any {
		resp, st := f.invoke(admin, cmd, req)
		if st != contract.StatusSuccess {
			t.Fatal(st)
		}
		return resp
	}
	for _, tc := range []struct {
		name string
		via  func(cmd datatype.CommandID, req any) any
		cmd  datatype.CommandID
		req  any
		want string
	}{
		{"add", groupsCmd, groupsdef.CmdAddGroup, groupsdef.AddGroupRequest{GroupId: 1, GroupName: "Kitchen"}, "04/00 1524000024010118"},
		{"add an unmapped group", groupsCmd, groupsdef.CmdAddGroup, groupsdef.AddGroupRequest{GroupId: 0x300}, "04/00 1524007e2501000318"},
		{"add group 0", groupsCmd, groupsdef.CmdAddGroup, groupsdef.AddGroupRequest{}, "04/00 1524008724010018"},
		{"view", groupsCmd, groupsdef.CmdViewGroup, groupsdef.ViewGroupRequest{GroupId: 1}, "04/01 152400002401012c02074b69746368656e18"},
		{"view a group there is not", groupsCmd, groupsdef.CmdViewGroup, groupsdef.ViewGroupRequest{GroupId: 9}, "04/01 1524008b2401092c020018"},
		{"membership", groupsCmd, groupsdef.CmdGetGroupMembership, groupsdef.GetGroupMembershipRequest{}, "04/02 152400fd360104011818"},
		{"membership in none", groupsCmd, groupsdef.CmdGetGroupMembership, groupsdef.GetGroupMembershipRequest{GroupList: []datatype.GroupID{9}}, "04/02 152400fd36011818"},
		{"remove", groupsCmd, groupsdef.CmdRemoveGroup, groupsdef.RemoveGroupRequest{GroupId: 1}, "04/03 1524000024010118"},
		{"remove it again", groupsCmd, groupsdef.CmdRemoveGroup, groupsdef.RemoveGroupRequest{GroupId: 1}, "04/03 1524008b24010118"},
		{"leave", groupcastCmd, groupcastdef.CmdLeaveGroup, groupcastdef.LeaveGroupRequest{GroupId: 1}, "65/02 15240001360104041818"},
		{"leave all", groupcastCmd, groupcastdef.CmdLeaveGroup, groupcastdef.LeaveGroupRequest{}, "65/02 1524000036011818"},
	} {
		if got := responseWire(t, tc.via(tc.cmd, tc.req)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
