// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"errors"
	"testing"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type fakeACLLister struct {
	entries []contract.ACLEntry
	err     error
}

func (f fakeACLLister) ListACL(_ context.Context, fabricIndex datatype.FabricIndex) ([]contract.ACLEntry, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []contract.ACLEntry
	for _, e := range f.entries {
		if e.FabricIndex == fabricIndex {
			out = append(out, e)
		}
	}
	return out, nil
}

// caseEntry is a CASE ACL entry on fabric f granting priv over the given
// targets (nil targets = all) without restricting subjects (wildcard).
func caseEntry(f uint8, priv datatype.Privilege, targets []contract.ACLTarget) contract.ACLEntry {
	return contract.ACLEntry{FabricIndex: datatype.FabricIndex(f), Privilege: priv, AuthMode: datatype.AuthModeCASE, Targets: targets}
}

// caseEntryWithSubjects is caseEntry plus a non-wildcard Subjects list.
// A request whose (NodeID, CATs) tuple does not satisfy at least one
// listed subject must be denied per Matter §9.10.5.7 and chip
// src/access/AccessControl.cpp:464-509.
func caseEntryWithSubjects(f uint8, priv datatype.Privilege, subjects []uint64, targets []contract.ACLTarget) contract.ACLEntry {
	return contract.ACLEntry{
		FabricIndex: datatype.FabricIndex(f),
		Privilege:   priv,
		AuthMode:    datatype.AuthModeCASE,
		Subjects:    subjects,
		Targets:     targets,
	}
}

const (
	privView    = datatype.PrivilegeView
	privOperate = datatype.PrivilegeOperate
	privManage  = datatype.PrivilegeManage
)

func TestTopologyDispatcher_CheckACL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const ep datatype.EndpointNumber = 1
	const onOff datatype.ClusterID = 0x0006
	const otherCluster datatype.ClusterID = 0x0008
	const peerA uint64 = 0x00000000_0001B669 // commissioner's operational NodeID
	const peerB uint64 = 0x00000000_0002CCCC // foreign resident on same fabric

	// CAT subject helpers mirror chip src/lib/core/CASEAuthTag.h packing:
	// nodeID = 0xFFFF'FFFD'0000'0000 | (identifier<<16 | version).
	const catSubjectAdminV1 uint64 = 0xFFFFFFFD_0001_0001 // identifier=0x0001, version=0x0001
	const catSubjectAdminV2 uint64 = 0xFFFFFFFD_0001_0002 // identifier=0x0001, version=0x0002
	const catSubjectOpsV1 uint64 = 0xFFFFFFFD_0042_0001   // identifier=0x0042, version=0x0001
	// And the matching peer-CAT entries: 32-bit packed identifier+version.
	const catNocAdminV1 uint32 = 0x0001_0001
	const catNocAdminV2 uint32 = 0x0001_0002
	const catNocOpsV1 uint32 = 0x0042_0001

	tests := []struct {
		name       string
		lister     ACLLister
		fabric     datatype.FabricIndex
		subjNodeID datatype.NodeID
		subjCATs   []uint32
		cluster    datatype.ClusterID
		required   datatype.Privilege
		want       contract.Status
	}{
		// A dispatcher with no ACL source cannot tell an authorised
		// controller from any other node that completed CASE, so it must
		// deny. Granting instead would hang the whole gate off one wiring
		// line in the composition root whose removal nothing observes.
		{"nil lister denies operational access", nil, 1, datatype.NodeID(peerA), nil, onOff, privManage, contract.StatusUnsupportedAccess},
		{"nil lister denies even a view read", nil, 1, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusUnsupportedAccess},
		// Fabric 0 is no grant: the implicit Administer is keyed on the
		// PASE auth mode (TestPASEStillPassesTheAccessCheck), not on a
		// missing fabric.
		{"nil lister denies fabric 0 without the PASE auth mode", nil, 0, 0, nil, onOff, privManage, contract.StatusUnsupportedAccess},
		// The deliberate opt-out: a setup that runs without stored entries
		// says so, and then behaves as an all-granting fabric.
		{"unenforced lister grants", UnenforcedACL{}, 1, datatype.NodeID(peerA), nil, onOff, privManage, contract.StatusSuccess},
		{"fabric 0 without the PASE auth mode is denied", fakeACLLister{}, 0, 0, nil, onOff, privManage, contract.StatusUnsupportedAccess},
		{
			"administer wildcard subjects grants operate",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}},
			1, datatype.NodeID(peerA), nil, onOff, privOperate, contract.StatusSuccess,
		},
		{
			"view wildcard subjects denies operate",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeView, nil)}},
			1, datatype.NodeID(peerA), nil, onOff, privOperate, contract.StatusUnsupportedAccess,
		},
		{
			"view wildcard subjects grants view",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeView, nil)}},
			1, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusSuccess,
		},
		{
			"cluster-scoped operate matches target cluster",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, []contract.ACLTarget{{Cluster: new(onOff)}})}},
			1, datatype.NodeID(peerA), nil, onOff, privOperate, contract.StatusSuccess,
		},
		{
			"cluster-scoped operate denies other cluster",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, []contract.ACLTarget{{Cluster: new(onOff)}})}},
			1, datatype.NodeID(peerA), nil, otherCluster, privOperate, contract.StatusUnsupportedAccess,
		},
		{
			"foreign fabric with no entry is denied",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}},
			2, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusUnsupportedAccess,
		},
		{
			"non-CASE (group) entry does not grant CASE access",
			fakeACLLister{entries: []contract.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeGroup}}},
			1, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusUnsupportedAccess,
		},
		{
			"store error fails closed",
			fakeACLLister{err: errors.New("db down")},
			1, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusUnsupportedAccess,
		},

		// Subject matching (Matter §9.10.5.7 + chip AccessControl.cpp:464-509).
		{
			"explicit subject node id matches",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{peerA}, nil)}},
			1, datatype.NodeID(peerA), nil, onOff, privOperate, contract.StatusSuccess,
		},
		{
			"explicit subject node id mismatch denies",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{peerA}, nil)}},
			1, datatype.NodeID(peerB), nil, onOff, privOperate, contract.StatusUnsupportedAccess,
		},
		{
			"multi-subject list grants on any match",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeOperate, []uint64{peerA, peerB}, nil)}},
			1, datatype.NodeID(peerB), nil, onOff, privOperate, contract.StatusSuccess,
		},
		{
			"explicit subject list with no match denies even with wildcard target",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{peerA}, nil)}},
			1, datatype.NodeID(peerB), nil, otherCluster, privView, contract.StatusUnsupportedAccess,
		},

		// CAT subject matching (chip CheckSubjectAgainstCATs, CASEAuthTag.h:184-200).
		{
			"CAT subject grants when peer holds same identifier+version",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{catSubjectAdminV1}, nil)}},
			1, datatype.NodeID(peerA),
			[]uint32{catNocAdminV1},
			onOff, privManage, contract.StatusSuccess,
		},
		{
			"CAT subject grants when peer holds higher version than entry",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{catSubjectAdminV1}, nil)}},
			1, datatype.NodeID(peerA),
			[]uint32{catNocAdminV2},
			onOff, privManage, contract.StatusSuccess,
		},
		{
			"CAT subject denies when peer holds lower version than entry",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{catSubjectAdminV2}, nil)}},
			1, datatype.NodeID(peerA),
			[]uint32{catNocAdminV1},
			onOff, privView, contract.StatusUnsupportedAccess,
		},
		{
			"CAT subject denies when identifier differs",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{catSubjectAdminV1}, nil)}},
			1, datatype.NodeID(peerA),
			[]uint32{catNocOpsV1},
			onOff, privView, contract.StatusUnsupportedAccess,
		},
		{
			"CAT subject denies when peer has no CATs",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{catSubjectAdminV1}, nil)}},
			1, datatype.NodeID(peerA), nil, onOff, privView, contract.StatusUnsupportedAccess,
		},
		{
			"mixed subjects: CAT match wins even when node id mismatches",
			fakeACLLister{entries: []contract.ACLEntry{caseEntryWithSubjects(1, datatype.PrivilegeAdminister, []uint64{peerA, catSubjectOpsV1}, nil)}},
			1, datatype.NodeID(peerB),
			[]uint32{catNocOpsV1},
			onOff, privOperate, contract.StatusSuccess,
		},
		// A granted set, not a rank. ProxyView brings View; Operate, Manage and
		// Administer do not bring ProxyView, and View does not either
		// (matter.js FabricAccessControl.ts:148-173, #addGrantedPrivilege).
		{"Operate does not grant ProxyView", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeOperate, nil)}}, 1, 0, nil, onOff, datatype.PrivilegeProxyView, contract.StatusUnsupportedAccess},
		{"Administer does not grant ProxyView", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}}, 1, 0, nil, onOff, datatype.PrivilegeProxyView, contract.StatusUnsupportedAccess},
		{"View does not grant ProxyView", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeView, nil)}}, 1, 0, nil, onOff, datatype.PrivilegeProxyView, contract.StatusUnsupportedAccess},
		{"ProxyView grants ProxyView", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeProxyView, nil)}}, 1, 0, nil, onOff, datatype.PrivilegeProxyView, contract.StatusSuccess},
		{"ProxyView grants View", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeProxyView, nil)}}, 1, 0, nil, onOff, privView, contract.StatusSuccess},
		{"ProxyView does not grant Operate", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeProxyView, nil)}}, 1, 0, nil, onOff, privOperate, contract.StatusUnsupportedAccess},
		{
			"ProxyView beside Operate keeps ProxyView",
			fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeProxyView, nil), caseEntry(1, datatype.PrivilegeOperate, nil)}},
			1, 0, nil, onOff, datatype.PrivilegeProxyView, contract.StatusSuccess,
		},
		{"Manage grants Operate", fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeManage, nil)}}, 1, 0, nil, onOff, privOperate, contract.StatusSuccess},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := &TopologyDispatcher{}
			d.SetACLLister(tt.lister)
			got := d.CheckACL(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: tt.fabric, NodeID: tt.subjNodeID, CATs: tt.subjCATs}, ep, tt.cluster, tt.required)
			if got != tt.want {
				t.Fatalf("CheckACL = 0x%02X, want 0x%02X", got, tt.want)
			}
		})
	}
}

// TopologyDispatcher must satisfy im.ACLChecker so the IM read/write/invoke
// gates engage in production.
func TestTopologyDispatcher_ImplementsACLChecker(t *testing.T) {
	t.Parallel()
	var _ im.ACLChecker = (*TopologyDispatcher)(nil)
}

// TestEndpointHasDeviceType verifies the device-type resolver behind
// DeviceType-restricted ACL targets: the root endpoint reports RootNode,
// the aggregator endpoint (ID 1) reports AggregatorEndpoint, and a
// bridged endpoint reports both its own primary device type and the
// universal BridgedNode tag. A nil endpoint (unresolved) never matches.
// Mirrors chip src/access/AccessControl.h:48-54 DeviceTypeResolver /
// src/access/ProviderDeviceTypeResolver.h:34 at 043d5633.
func TestEndpointHasDeviceType(t *testing.T) {
	t.Parallel()
	root := &Endpoint{Version: versiontest.Profile(), ID: 0}
	agg := &Endpoint{Version: versiontest.Profile(), ID: 1, Aggregator: true}
	bridged := &Endpoint{Version: versiontest.Profile(), ID: 5, DeviceType: 0x0100} // OnOffLight: a composed endpoint lists further device types in its
	// Descriptor (here Power Source, 0x0011); a target naming one of them
	// matches, as both references match the endpoint's whole list.
	composed := &Endpoint{Version: versiontest.Profile(), ID: 6, DeviceType: 0x0100, DeviceTypes: []datatype.DeviceTypeID{0x0011}}
	part := &Endpoint{Version: versiontest.Profile(), ID: 7, Part: true, DeviceType: 0x0100, DeviceTypes: []datatype.DeviceTypeID{0x0011}}
	// A root whose attached Descriptor lists more than RootNode (OTA
	// Requestor, 0x0012): the ACL answers from that list.
	rootDesc, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{
		{DeviceType: deviceTypeRootNode, Revision: 1}, {DeviceType: 0x0012, Revision: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rootListed := &Endpoint{Version: versiontest.Profile(), ID: 0}
	rootListed.PublishClusterServers([]contract.ClusterServer{rootDesc})

	cases := []struct {
		name       string
		ep         *Endpoint
		deviceType datatype.DeviceTypeID
		want       bool
	}{
		{"root matches RootNode", root, deviceTypeRootNode, true},
		{"root denies AggregatorEndpoint", root, deviceTypeAggregator, false},
		{"aggregator matches AggregatorEndpoint", agg, deviceTypeAggregator, true},
		{"aggregator denies RootNode", agg, deviceTypeRootNode, false},
		{"bridged matches own primary type", bridged, 0x0100, true},
		{"bridged matches BridgedNode", bridged, matterDeviceTypeBridgedNode, true},
		{"bridged denies an unrelated type", bridged, 0x0102, false},
		{"nil endpoint denies", nil, deviceTypeRootNode, false},
		{"composed matches a further listed type", composed, 0x0011, true},
		{"composed matches its primary type", composed, 0x0100, true},
		{"composed matches BridgedNode", composed, matterDeviceTypeBridgedNode, true},
		{"composed denies an unlisted type", composed, 0x0102, false},
		{"part matches a further listed type", part, 0x0011, true},
		{"part denies BridgedNode", part, matterDeviceTypeBridgedNode, false},
		{"root matches its Descriptor's further type", rootListed, 0x0012, true},
		{"root with a Descriptor matches RootNode", rootListed, deviceTypeRootNode, true},
		{"root with a Descriptor denies an unlisted type", rootListed, 0x0013, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := endpointHasDeviceType(tc.ep, tc.deviceType); got != tc.want {
				t.Errorf("endpointHasDeviceType(ep, 0x%04X) = %v, want %v", tc.deviceType, got, tc.want)
			}
		})
	}
}

// TestAclTargetMatches_DeviceTypeOnly verifies that an ACLTarget whose
// only restriction is DeviceType (chip AccessControl.cpp:529-530
// `IsDeviceTypeOnEndpoint(target.deviceType, requestPath.endpoint)`)
// matches an endpoint hosting that device type — either as its primary
// type or via the universal BridgedNode tag — and denies both a
// non-hosted type and an unresolved (nil) endpoint.
func TestAclTargetMatches_DeviceTypeOnly(t *testing.T) {
	t.Parallel()
	const hostedType datatype.DeviceTypeID = 0x0100 // OnOffLight — the fixture endpoint's primary type
	const otherType datatype.DeviceTypeID = 0x0102  // not hosted by the fixture endpoint
	const ep datatype.EndpointNumber = 5
	const anyCluster datatype.ClusterID = 0x0006

	bridged := &Endpoint{Version: versiontest.Profile(), ID: ep, DeviceType: 0x0100}

	cases := []struct {
		name   string
		ep     *Endpoint
		target contract.ACLTarget
		want   bool
	}{
		{"matches bridged primary device type", bridged, contract.ACLTarget{DeviceType: new(hostedType)}, true},
		{"matches via BridgedNode", bridged, contract.ACLTarget{DeviceType: new(matterDeviceTypeBridgedNode)}, true},
		{"denies a non-hosted device type", bridged, contract.ACLTarget{DeviceType: new(otherType)}, false},
		{"nil endpoint denies", nil, contract.ACLTarget{DeviceType: new(hostedType)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := aclTargetMatches([]contract.ACLTarget{tc.target}, tc.ep, ep, anyCluster)
			if got != tc.want {
				t.Errorf("aclTargetMatches(...) = %v, want %v", got, tc.want)
			}
		})
	}
}
