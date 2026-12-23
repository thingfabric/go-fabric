// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package aclrule

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestCASEGrant holds the filter chain in its order: a non-CASE entry, a
// subject list without the requester and targets that miss the path grant
// nothing; an entry that passes all three grants its privilege's set.
func TestCASEGrant(t *testing.T) {
	t.Parallel()
	ep := datatype.EndpointNumber(1)
	onOff := datatype.ClusterID(0x0006)
	level := datatype.ClusterID(0x0008)
	light := datatype.DeviceTypeID(0x0100)
	noDeviceType := func(datatype.DeviceTypeID) bool { return false }
	isLight := func(dt datatype.DeviceTypeID) bool { return dt == light }
	operate := contract.ACLEntry{
		Privilege: datatype.PrivilegeOperate, AuthMode: datatype.AuthModeCASE,
		Subjects: []uint64{0x11}, Targets: []contract.ACLTarget{{Endpoint: &ep, Cluster: &onOff}},
	}
	cat := uint64(0xFFFF_FFFD_0001_0002) // identifier 1, version 2
	cases := []struct {
		name  string
		entry func(e contract.ACLEntry) contract.ACLEntry
		node  datatype.NodeID
		cats  []uint32
		path  datatype.ClusterID
		dt    func(datatype.DeviceTypeID) bool
		want  datatype.Privilege
		grant bool
	}{
		{"the entry", nil, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeOperate, true},
		{"View under it", nil, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeView, true},
		{"not Manage", nil, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeManage, false},
		{"another node", nil, 0x12, nil, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"another cluster", nil, 0x11, nil, level, noDeviceType, datatype.PrivilegeOperate, false},
		{"group auth mode", func(e contract.ACLEntry) contract.ACLEntry { e.AuthMode = datatype.AuthModeGroup; return e }, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"wildcard subjects and targets", func(e contract.ACLEntry) contract.ACLEntry { e.Subjects, e.Targets = nil, nil; return e }, 0x99, nil, level, noDeviceType, datatype.PrivilegeOperate, true},
		{"CAT of a newer version", func(e contract.ACLEntry) contract.ACLEntry { e.Subjects = []uint64{cat}; return e }, 0x99, []uint32{0x0001_0003}, onOff, noDeviceType, datatype.PrivilegeOperate, true},
		{"CAT of an older version", func(e contract.ACLEntry) contract.ACLEntry { e.Subjects = []uint64{cat}; return e }, 0x99, []uint32{0x0001_0001}, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"device type hosted", func(e contract.ACLEntry) contract.ACLEntry {
			e.Targets = []contract.ACLTarget{{DeviceType: &light}}
			return e
		}, 0x11, nil, level, isLight, datatype.PrivilegeOperate, true},
		{"device type unknown", func(e contract.ACLEntry) contract.ACLEntry {
			e.Targets = []contract.ACLTarget{{DeviceType: &light}}
			return e
		}, 0x11, nil, level, noDeviceType, datatype.PrivilegeOperate, false},
		{"Manage brings Operate", func(e contract.ACLEntry) contract.ACLEntry { e.Privilege = datatype.PrivilegeManage; return e }, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeOperate, true},
		{"ProxyView brings View", func(e contract.ACLEntry) contract.ACLEntry { e.Privilege = datatype.PrivilegeProxyView; return e }, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeView, true},
		{"View is View only", func(e contract.ACLEntry) contract.ACLEntry { e.Privilege = datatype.PrivilegeView; return e }, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"CAT entry of version 0", func(e contract.ACLEntry) contract.ACLEntry { e.Subjects = []uint64{0xFFFF_FFFD_0001_0000}; return e }, 0x99, []uint32{0x0001_0001, 0x0001_0002}, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"CAT of another identifier, a zero CAT, a CAT without version", func(e contract.ACLEntry) contract.ACLEntry { e.Subjects = []uint64{cat}; return e }, 0x99, []uint32{0, 0x0002_0005, 0x0001_0000}, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"another target endpoint", func(e contract.ACLEntry) contract.ACLEntry {
			other := datatype.EndpointNumber(2)
			e.Targets = []contract.ACLTarget{{Endpoint: &other}}
			return e
		}, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeOperate, false},
		{"ProxyView beside the hierarchy", func(e contract.ACLEntry) contract.ACLEntry { e.Privilege = datatype.PrivilegeAdminister; return e }, 0x11, nil, onOff, noDeviceType, datatype.PrivilegeProxyView, false},
	}
	for _, tc := range cases {
		e := operate
		if tc.entry != nil {
			e = tc.entry(e)
		}
		if got := CASEGrant(e, tc.node, tc.cats, ep, tc.path, tc.dt).Grants(tc.want); got != tc.grant {
			t.Errorf("%s: grants %v = %v, want %v", tc.name, tc.want, got, tc.grant)
		}
	}
	if GrantedBy(datatype.Privilege(9)) != 0 || GrantedBy(datatype.PrivilegeAdminister).Grants(datatype.Privilege(0)) {
		t.Error("an unknown privilege granted, or a required privilege outside the five was satisfied")
	}
}
