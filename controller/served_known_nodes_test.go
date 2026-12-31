// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServedClustersAreForKnownNodes: the entry of the served OTA provider
// names the nodes the registry holds. Once the host forgot the only one there
// is no entry: one without a subject would admit every node of the fabric.
func TestServedClustersAreForKnownNodes(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	fabric := r.peer(t).FabricIndex
	operate := func() (entries []contract.ACLEntry) {
		all, err := controller.ServedACL(t.Context(), r.c, fabric)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			if len(e.Subjects) == 0 {
				t.Errorf("an entry without a subject: %+v", e)
			}
			if e.Privilege == datatype.PrivilegeOperate {
				entries = append(entries, e)
			}
		}
		return entries
	}
	if got := operate(); len(got) != 1 || !slices.Equal(got[0].Subjects, []uint64{uint64(r.peer(t).NodeID)}) || len(got[0].Targets) != 1 {
		t.Errorf("entries %+v, want the provider's for the one node", got)
	}
	if other, err := controller.ServedACL(t.Context(), r.c, fabric+1); err != nil || len(other) != 0 {
		t.Errorf("another fabric: %+v, %v", other, err)
	}
	r.run(t, func(ctx context.Context) error { return r.c.Registry().Forget(ctx, r.n) })
	if got := operate(); len(got) != 0 {
		t.Errorf("entries %+v after the node was forgotten, want none", got)
	}
}
