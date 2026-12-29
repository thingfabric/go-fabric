// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestGroupKeyMapRulesAreOne: a binding is judged alike whether a controller
// writes the GroupKeyMap or Groupcast adds one entry to it, down to the
// message.
func TestGroupKeyMapRulesAreOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		held  int
		group datatype.GroupID
		set   uint16
		want  contract.Status
	}{
		"the IPK's key set":                      {group: 1, set: 0, want: contract.StatusConstraintError},
		"the IPK's key set, an unmappable group": {group: 0, set: 0, want: contract.StatusConstraintError},
		"group 0":                                {group: 0, set: 1, want: contract.StatusInvalidAction},
		"a universal group":                      {group: 0xFF00, set: 1, want: contract.StatusInvalidAction},
		"the last free place":                    {held: 3, group: 0xFEFF, set: 1},
		"one more than there are":                {held: 4, group: 0xFEFF, set: 1, want: contract.StatusResourceExhausted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := memstore.New()
			if _, err := st.AddFabric(ctx, store.FabricRecord{FabricID: 1, RootPublicKey: []byte{4, 1}}); err != nil {
				t.Fatal(err)
			}
			g, err := NewGroupKeyManagement(GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st, MaxGroupsPerFabric: 4})
			if err != nil {
				t.Fatal(err)
			}
			var list []gkmdef.GroupKeyMapStruct
			for i := range tc.held {
				e := gkmdef.GroupKeyMapStruct{GroupId: datatype.GroupID(i + 1), GroupKeySetId: 1} //nolint:gosec // a few
				if err := g.setGroupKeyMapping(ctx, 1, e.GroupId, e.GroupKeySetId); err != nil {
					t.Fatal(err)
				}
				list = append(list, e)
			}
			written := g.validateGroupKeyMap(append(list, gkmdef.GroupKeyMapStruct{GroupId: tc.group, GroupKeySetId: tc.set}))
			added := g.checkGroupKeyMapping(ctx, 1, tc.group, tc.set)
			if specserver.StatusOf(written) != tc.want || specserver.StatusOf(added) != tc.want {
				t.Fatalf("written: %v, added: %v; want status %v of both", written, added, tc.want)
			}
			if written != nil && written.Error() != added.Error() {
				t.Errorf("written: %q, added: %q; want one message", written, added)
			}
		})
	}
}
