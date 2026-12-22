// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// privilegeServer is an OnOff server whose description states the
// privilege maps a test hands it.
type privilegeServer struct {
	read, write map[datatype.AttributeID]datatype.Privilege
	invoke      map[datatype.CommandID]datatype.Privilege
}

func (privilegeServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (privilegeServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (privilegeServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (s privilegeServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:               0x0006,
		Attributes:       []datatype.AttributeID{0x0000},
		AcceptedCommands: []datatype.CommandID{0x00},
		ReadPrivilege:    s.read,
		WritePrivilege:   s.write,
		InvokePrivilege:  s.invoke,
	}
}

// TestAssemblyRefusesNonRequirementPrivilege (F-db91886c-15): a cluster
// description's ReadPrivilege, WritePrivilege and InvokePrivilege state
// only View, Operate, Manage or Administer; ProxyView, an explicit 0 or a
// level above Administer refuses the assembly with
// ErrPrivilegeNotRequirement, naming the cluster, the element and the
// value. The grant set itself stays as dispatcher_acl_test.go pins it.
func TestAssemblyRefusesNonRequirementPrivilege(t *testing.T) {
	t.Parallel()
	type maps struct {
		read, write map[datatype.AttributeID]datatype.Privilege
		invoke      map[datatype.CommandID]datatype.Privilege
	}
	attr := func(p datatype.Privilege) map[datatype.AttributeID]datatype.Privilege {
		return map[datatype.AttributeID]datatype.Privilege{0x0000: p}
	}
	cmd := func(p datatype.Privilege) map[datatype.CommandID]datatype.Privilege {
		return map[datatype.CommandID]datatype.Privilege{0x00: p}
	}
	cases := []struct {
		name string
		m    maps
		want string // empty: the assembly succeeds
	}{
		{"read ProxyView", maps{read: attr(datatype.PrivilegeProxyView)}, "read of attribute 0x0000 requires 2"},
		{"read 0", maps{read: attr(0)}, "read of attribute 0x0000 requires 0"},
		{"read 6", maps{read: attr(6)}, "read of attribute 0x0000 requires 6"},
		{"write ProxyView", maps{write: attr(datatype.PrivilegeProxyView)}, "write of attribute 0x0000 requires 2"},
		{"write 0", maps{write: attr(0)}, "write of attribute 0x0000 requires 0"},
		{"write 6", maps{write: attr(6)}, "write of attribute 0x0000 requires 6"},
		{"invoke ProxyView", maps{invoke: cmd(datatype.PrivilegeProxyView)}, "invoke of command 0x0000 requires 2"},
		{"invoke 0", maps{invoke: cmd(0)}, "invoke of command 0x0000 requires 0"},
		{"invoke 6", maps{invoke: cmd(6)}, "invoke of command 0x0000 requires 6"},
		{"all View", maps{read: attr(datatype.PrivilegeView), write: attr(datatype.PrivilegeView), invoke: cmd(datatype.PrivilegeView)}, ""},
		{"all Operate", maps{read: attr(datatype.PrivilegeOperate), write: attr(datatype.PrivilegeOperate), invoke: cmd(datatype.PrivilegeOperate)}, ""},
		{"all Manage", maps{read: attr(datatype.PrivilegeManage), write: attr(datatype.PrivilegeManage), invoke: cmd(datatype.PrivilegeManage)}, ""},
		{"all Administer", maps{read: attr(datatype.PrivilegeAdminister), write: attr(datatype.PrivilegeAdminister), invoke: cmd(datatype.PrivilegeAdminister)}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := privilegeServer{read: tc.m.read, write: tc.m.write, invoke: tc.m.invoke}
			s := Spec{
				StableKey: StringKey("priv"), DeviceType: 0x0100, FriendlyName: "priv",
				Source: spareCapSource{srvs: []contract.ClusterServer{srv}},
			}
			_, err := c3Assembler(t).Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{s}}})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Assemble: %v, want success", err)
				}
				return
			}
			if !errors.Is(err, ErrPrivilegeNotRequirement) {
				t.Fatalf("Assemble: %v, want ErrPrivilegeNotRequirement", err)
			}
			for _, part := range []string{"priv", "cluster 0x0006", tc.want} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("Assemble error %q does not name %q", err, part)
				}
			}
		})
	}
}
