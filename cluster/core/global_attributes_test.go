// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestGlobalAttributesOfTheCredentialServers holds what
// OperationalCredentials and GroupKeyManagement answer for the global
// attributes, the order of each list included, and what they describe: their
// commands, what is reported and which privilege each element asks for.
func TestGlobalAttributesOfTheCredentialServers(t *testing.T) {
	t.Parallel()
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: memstore.New()})
	if err != nil {
		t.Fatal(err)
	}
	const administer, manage = datatype.PrivilegeAdminister, datatype.PrivilegeManage
	for name, tc := range map[string]struct {
		srv                 contract.ClusterServer
		id                  datatype.ClusterID
		revision            uint16
		attributes          []datatype.AttributeID
		accepted, generated []datatype.CommandID
		reportable          []datatype.AttributeID
		read, write         map[datatype.AttributeID]datatype.Privilege
	}{
		"OperationalCredentials": {
			srv: newOpcreds(t), id: 0x003E, revision: 2,
			attributes: []datatype.AttributeID{0, 1, 2, 3, 4, 5},
			accepted:   []datatype.CommandID{0x00, 0x02, 0x04, 0x06, 0x07, 0x09, 0x0A, 0x0B, 0x0C, 0x0D},
			generated:  []datatype.CommandID{0x01, 0x03, 0x05, 0x08, 0x0E},
			reportable: []datatype.AttributeID{1, 3, 5},
			read:       map[datatype.AttributeID]datatype.Privilege{0: administer},
		},
		"GroupKeyManagement": {
			srv: gkm, id: 0x003F, revision: 4,
			attributes: []datatype.AttributeID{0, 1, 2, 3},
			accepted:   []datatype.CommandID{0x00, 0x01, 0x03, 0x04},
			generated:  []datatype.CommandID{0x02, 0x05},
			reportable: []datatype.AttributeID{1},
			write:      map[datatype.AttributeID]datatype.Privilege{0: manage},
		},
	} {
		for attrID, want := range map[datatype.AttributeID]any{
			0xFFFC: uint32(0),
			0xFFFD: tc.revision,
			0xFFF8: tc.generated,
			0xFFF9: tc.accepted,
			0xFFFB: slices.Concat(tc.attributes, []datatype.AttributeID{0xFFFC, 0xFFFD, 0xFFF8, 0xFFF9, 0xFFFB}),
		} {
			for _, subject := range []contract.Subject{contract.InternalSubject(), {AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}} {
				if got, ok := tc.srv.MatterRead(contract.WithSubject(context.Background(), subject), attrID); !ok || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: attribute %#x = %T %v, %v; want %T %v", name, attrID, got, got, ok, want, want)
				}
			}
		}
		d := tc.srv.MatterDescribe()
		invoke := map[datatype.CommandID]datatype.Privilege{}
		for _, c := range tc.accepted {
			invoke[c] = administer
		}
		for what, pair := range map[string][2]any{
			"id":               {d.ID, tc.id},
			"attributes":       {slices.DeleteFunc(slices.Clone(d.Attributes), func(a datatype.AttributeID) bool { return a >= 0xF000 }), tc.attributes},
			"accepted":         {d.AcceptedCommands, tc.accepted},
			"generated":        {d.GeneratedCommands, tc.generated},
			"reportable":       {d.Reportable, tc.reportable},
			"read privilege":   {d.ReadPrivilege, tc.read},
			"write privilege":  {d.WritePrivilege, tc.write},
			"invoke privilege": {d.InvokePrivilege, invoke},
			"filtered read":    {d.FilteredRead, true},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("%s: %s %v, want %v", name, what, pair[0], pair[1])
			}
		}
	}
}
