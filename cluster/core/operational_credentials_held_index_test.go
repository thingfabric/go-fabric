// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// nextIndex makes idx the next index the store hands out.
func (r *rowRig) nextIndex(ctx context.Context, t *testing.T, idx datatype.FabricIndex) {
	t.Helper()
	if err := r.st.SetMetadataCounter(ctx, "next_fabric_index", uint64(idx)); err != nil {
		t.Fatal(err)
	}
}

// TestFabricIndexIsHeldWhileItsRemovalIsTold: while the hooks of a fabric's
// removal run, on another goroutine or in the very hook, an AddNOC gets
// another index and waits for nobody; once they ran the index is free, also
// when one of them panicked.
func TestFabricIndexIsHeldWhileItsRemovalIsTold(t *testing.T) {
	t.Parallel()
	for backing, open := range rowBackings {
		t.Run(backing+"/another goroutine", func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(t.Context())
			r := newRowRig(t, newRowStore(open(t)), nil)
			idx, _ := r.commission(ctx, t)
			telling, gate, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unhook := r.oc.OnFabricRemoved(func(context.Context, datatype.FabricIndex) { close(telling); <-gate })
			go func() {
				defer close(ended)
				if err := r.oc.RemoveFabric(ctx, idx); err != nil {
					t.Errorf("RemoveFabric: %v", err)
				}
			}()
			<-telling
			r.nextIndex(ctx, t, idx)
			if got, _ := r.commission(ctx, t); got == idx {
				t.Errorf("AddNOC took index %d while its removal was still told", got)
			}
			close(gate)
			<-ended
			unhook()
			r.nextIndex(ctx, t, idx)
			if got, _ := r.commission(ctx, t); got != idx {
				t.Errorf("AddNOC took index %d after the removal, want the free %d", got, idx)
			}
		})
		t.Run(backing+"/in the hook, which panics", func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(t.Context())
			r := newRowRig(t, newRowStore(open(t)), nil)
			idx, _ := r.commission(ctx, t)
			var within datatype.FabricIndex
			unhook := r.oc.OnFabricRemoved(func(context.Context, datatype.FabricIndex) {
				r.nextIndex(ctx, t, idx)
				within, _ = r.commission(ctx, t)
				panic("a host's hook")
			})
			if err := r.oc.RemoveFabric(ctx, idx); err != nil {
				t.Fatalf("RemoveFabric: %v", err)
			}
			unhook()
			if within == 0 || within == idx {
				t.Errorf("AddNOC in the hook took index %d, want another than %d", within, idx)
			}
			r.nextIndex(ctx, t, idx)
			if got, _ := r.commission(ctx, t); got != idx {
				t.Errorf("AddNOC took index %d after the hook's panic, want the free %d", got, idx)
			}
		})
	}
}

// TestAddNOCDoesNotTakeTheIndexItSettled: an AddNOC that rolls back the row
// an earlier fail-safe left uncommitted tells its removal at the end, so it
// does not take that row's index itself. The next AddNOC may.
func TestAddNOCDoesNotTakeTheIndexItSettled(t *testing.T) {
	t.Parallel()
	for backing, open := range rowBackings {
		t.Run(backing, func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(t.Context())
			r := newRowRig(t, newRowStore(open(t)), nil)
			r.arm(ctx, t)
			left, err := r.st.AddFabric(ctx, mstore.FabricRecord{FabricID: 0x77, NodeID: 7, RootPublicKey: make([]byte, 65), Pending: mstore.FabricPendingAdd})
			if err != nil {
				t.Fatal(err)
			}
			r.nextIndex(ctx, t, left)
			_, _, got := commissionTestFabric(ctx, t, r.oc)
			if r.removed.Load() != 1 {
				t.Fatalf("precondition: %d removals told, want the leftover row's", r.removed.Load())
			}
			if got == left {
				t.Errorf("AddNOC took index %d, whose removal it still had to tell", got)
			}
			if !r.commissioningComplete(ctx, t, got) {
				t.Fatal("CommissioningComplete failed")
			}
			r.nextIndex(ctx, t, left)
			if got, _ := r.commission(ctx, t); got != left {
				t.Errorf("the next AddNOC took index %d, want the free %d", got, left)
			}
		})
	}
}

// TestAddNOCWithoutAFreeIndexIsTableFull: a store without a free index
// answers as a full table does.
func TestAddNOCWithoutAFreeIndexIsTableFull(t *testing.T) {
	t.Parallel()
	ctx := overPASE(t.Context())
	r := newRowRig(t, newRowStore(rowBackings["memstore"](t)), nil)
	r.arm(ctx, t)
	req := prepareAddNOC(ctx, t, r.oc)
	r.st.setFault(func(op string) error {
		if op == "AddFabric" {
			return mstore.ErrFabricExhausted
		}
		return nil
	})
	resp, err := r.oc.MatterInvoke(overPASE(ctx), opcredsdef.CmdAddNoc, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := nocAnswer(resp).StatusCode; got != opcredsdef.NodeOperationalCertStatusTableFull {
		t.Errorf("AddNOC answers %d, want TableFull", got)
	}
}
