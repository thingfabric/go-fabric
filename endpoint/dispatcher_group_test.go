// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func groupEntry(f uint8, priv datatype.Privilege, subjects []uint64, targets []contract.ACLTarget) contract.ACLEntry {
	return contract.ACLEntry{FabricIndex: datatype.FabricIndex(f), Privilege: priv, AuthMode: datatype.AuthModeGroup, Subjects: subjects, Targets: targets}
}

// TestCheckACLForAGroupMessage pins the Group auth mode of matter.js
// FabricAccessControl: only Group entries apply, the subject is the group
// id (an empty list matches every group), a message without a valid key
// mapping matches nothing, and a Group entry granting Administer denies.
func TestCheckACLForAGroupMessage(t *testing.T) {
	t.Parallel()
	ep3 := datatype.EndpointNumber(3)
	onOff := datatype.ClusterID(0x0006)
	group := func(id uint16, valid bool) context.Context {
		return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{GroupID: datatype.GroupID(id), HasValidMapping: valid, Endpoints: []datatype.EndpointNumber{3}}})
	}
	cases := []struct {
		name    string
		entries []contract.ACLEntry
		ctx     context.Context
		priv    datatype.Privilege
		want    contract.Status
	}{
		{"Group entry for the group grants Operate", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, []uint64{0x0101}, nil)}, group(0x0101, true), privOperate, contract.StatusSuccess},
		{"Group entry for another group", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, []uint64{0x0202}, nil)}, group(0x0101, true), privOperate, contract.StatusUnsupportedAccess},
		{"empty subjects match every group", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, group(0x0101, true), privOperate, contract.StatusSuccess},
		{"Operate does not cover Manage", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, group(0x0101, true), privManage, contract.StatusUnsupportedAccess},
		{"a CASE entry does not apply to a group message", []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}, group(0x0101, true), privView, contract.StatusUnsupportedAccess},
		{"no valid key mapping matches nothing", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, group(0x0101, false), privView, contract.StatusUnsupportedAccess},
		// The zero value of the public contract.GroupSubject denies, even
		// against an entry that matches every group.
		{"the zero GroupSubject matches nothing", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{}}), privView, contract.StatusUnsupportedAccess},
		{"a Group entry may never grant Administer", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeAdminister, nil, nil)}, group(0x0101, true), privView, contract.StatusUnsupportedAccess},
		{"targets still apply", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, []contract.ACLTarget{{Endpoint: &ep3, Cluster: &onOff}})}, group(0x0101, true), privOperate, contract.StatusSuccess},
		{"a target elsewhere does not", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, []contract.ACLTarget{{Cluster: &onOff}})}, group(0x0101, true), privOperate, contract.StatusUnsupportedAccess},
		{"a Group entry does not grant a unicast CASE request", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, context.Background(), privOperate, contract.StatusUnsupportedAccess},
	}
	for _, tc := range cases {
		d := &TopologyDispatcher{topology: &Topology{Version: versiontest.Profile()}}
		d.SetACLLister(fakeACLLister{entries: tc.entries})
		cluster := uint32(0x0008)
		if tc.name == "targets still apply" {
			cluster = uint32(onOff)
		}
		subject := contract.SubjectOf(tc.ctx)
		if subject.AuthMode == datatype.AuthModeNone {
			subject.AuthMode = datatype.AuthModeCASE // a unicast request
		}
		subject.Fabric, subject.NodeID = 1, 0x1B669
		if got := d.CheckACL(tc.ctx, subject, 3, datatype.ClusterID(cluster), tc.priv); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// commandServer is a cluster server accepting a fixed command set.
type commandServer struct {
	fakeServer
	accepted []datatype.CommandID
	invoked  *[]uint16
	ep       datatype.EndpointNumber
}

// MatterDescribe implements [contract.ClusterServer].
func (c commandServer) MatterDescribe() contract.ClusterDescription {
	d := c.fakeServer.MatterDescribe()
	d.AcceptedCommands = c.accepted
	d.GeneratedCommands = nil
	return d
}

func (c commandServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	*c.invoked = append(*c.invoked, uint16(c.ep))
	return nil, nil
}

// TestInvokeAuthorizedExpandsToHostingEndpoints pins the wildcard command
// dispatch a group Invoke rides on (matter.js CommandInvokeResponse
// #processWildcard / #wildcardTargetOf): every endpoint hosting the
// cluster and accepting the command, in endpoint order, minus the ones the
// authorizer refuses.
func TestInvokeAuthorizedExpandsToHostingEndpoints(t *testing.T) {
	t.Parallel()
	var invoked []uint16
	mk := func(id uint16, accepted []datatype.CommandID) *Endpoint {
		srv := commandServer{fakeServer: fakeServer{id: 0x0006}, accepted: accepted, invoked: &invoked, ep: datatype.EndpointNumber(id)}
		return &Endpoint{
			Version: versiontest.Profile(),
			ID:      datatype.EndpointNumber(id), DeviceType: 0x0100, FriendlyName: "L", SourceKey: StringKey("k"),
			Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{srv}},
		}
	}
	topo := &Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1}, mk(2, []datatype.CommandID{2}), mk(3, []datatype.CommandID{0}), mk(4, []datatype.CommandID{2}), mk(5, []datatype.CommandID{2})}}
	d := NewTopologyDispatcher(topo)
	path := im.WildcardCommandPath{Cluster: 0x0006, Command: 2}
	res := d.InvokeAuthorized(context.Background(), contract.InternalSubject(), path, nil, func(ep datatype.EndpointNumber, _ datatype.ClusterID, _ datatype.CommandID) contract.Status {
		if ep == 5 {
			return contract.StatusUnsupportedAccess
		}
		return contract.StatusSuccess
	})
	if !slices.Equal(invoked, []uint16{2, 4}) || len(res) != 2 || res[0].Path.Endpoint != 2 {
		t.Fatalf("invoked %v (results %+v), want endpoints 2 and 4", invoked, res)
	}
	// A concrete path goes through Invoke.
	invoked = nil
	concrete := path.At(4)
	if res := d.Invoke(context.Background(), contract.InternalSubject(), concrete, nil); res.Status != contract.StatusSuccess || !slices.Equal(invoked, []uint16{4}) {
		t.Fatalf("concrete path: %+v / %v", res, invoked)
	}
}

// TestCheckGroupACLIgnoresCASEEntries pins checkGroupACL's AuthMode filter
// (matter.js FabricAccessControl #getIsdFromMessage gives a group message
// the Group auth mode, so only Group entries can match it). The CASE
// entries here are the shapes that would grant a group message without the
// filter: no subjects (any subject), and a subject equal to the group id.
// A CASE Administer entry is no test of it, since checkGroupACL denies a
// best privilege of Administer anyway.
func TestCheckGroupACLIgnoresCASEEntries(t *testing.T) {
	t.Parallel()
	const groupID = 5
	group := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeGroup, Group: contract.GroupSubject{GroupID: groupID, HasValidMapping: true, Endpoints: []datatype.EndpointNumber{3}}})
	onOff := uint32(0x0006)
	cases := []struct {
		name    string
		entries []contract.ACLEntry
		priv    datatype.Privilege
		want    contract.Status
	}{
		{"CASE Operate without subjects", []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}, privOperate, contract.StatusUnsupportedAccess},
		{"CASE Operate naming the group id", []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeOperate, []uint64{groupID}, nil)}, privOperate, contract.StatusUnsupportedAccess},
		{"CASE View without subjects", []contract.ACLEntry{caseEntry(1, datatype.PrivilegeView, nil)}, privView, contract.StatusUnsupportedAccess},
		{"CASE Manage does not lift a Group Operate entry", []contract.ACLEntry{caseEntry(1, datatype.PrivilegeManage, nil), groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, privManage, contract.StatusUnsupportedAccess},
		{"control: a Group entry for the group", []contract.ACLEntry{groupEntry(1, datatype.PrivilegeOperate, []uint64{groupID}, nil)}, privOperate, contract.StatusSuccess},
		{"control: a Group entry beside CASE entries", []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil), groupEntry(1, datatype.PrivilegeOperate, nil, nil)}, privOperate, contract.StatusSuccess},
	}
	for _, tc := range cases {
		d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile()})
		d.SetACLLister(fakeACLLister{entries: tc.entries})
		if got := d.CheckACL(group, func() contract.Subject { s := contract.SubjectOf(group); s.Fabric = 1; return s }(), 3, datatype.ClusterID(onOff), tc.priv); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
