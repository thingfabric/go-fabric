// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/datatype"
)

// TestParityMatterJS_FabricFilterContextThreading verifies the
// WithFabricFilter / FabricFilterFromContext roundtrip.
// Mirrors matter.js
// packages/node/src/node/server/InteractionServer.ts:326 at effbe2151
// (#executeReadInteraction builds the read's context with the request's
// isFabricFiltered) — the context must carry the flag through the call
// stack unchanged.
func TestParityMatterJS_FabricFilterContextThreading(t *testing.T) {
	t.Parallel()

	t.Run("no_filter_context_returns_defaults", func(t *testing.T) {
		t.Parallel()
		filtered, fabricIndex := contract.InternalSubject().FabricFiltered, contract.InternalSubject().Fabric
		if filtered {
			t.Errorf("filtered: got true, want false for plain context")
		}
		if fabricIndex != 0 {
			t.Errorf("fabricIndex: got %d, want 0 for plain context", fabricIndex)
		}
	})

	t.Run("filter_false_fabricIndex_zero", func(t *testing.T) {
		t.Parallel()
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE})
		filtered, fabricIndex := contract.SubjectOf(ctx).FabricFiltered, contract.SubjectOf(ctx).Fabric
		if filtered {
			t.Errorf("filtered: got true, want false")
		}
		if fabricIndex != 0 {
			t.Errorf("fabricIndex: got %d, want 0", fabricIndex)
		}
	})

	t.Run("filter_true_fabricIndex_nonzero", func(t *testing.T) {
		t.Parallel()
		const wantFabric datatype.FabricIndex = 3
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: wantFabric, FabricFiltered: true})
		filtered, fabricIndex := contract.SubjectOf(ctx).FabricFiltered, contract.SubjectOf(ctx).Fabric
		if !filtered {
			t.Errorf("filtered: got false, want true")
		}
		if fabricIndex != wantFabric {
			t.Errorf("fabricIndex: got %d, want %d", fabricIndex, wantFabric)
		}
	})

	t.Run("inner_context_shadows_outer", func(t *testing.T) {
		t.Parallel()
		// Outer: fabric 1. Inner: fabric 2. The dispatcher may
		// in theory re-wrap the context; inner must win.
		outer := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
		inner := contract.WithSubject(outer, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
		fabricIndex := contract.SubjectOf(inner).Fabric
		if fabricIndex != 2 {
			t.Errorf("fabricIndex: got %d, want 2 (inner context should shadow outer)", fabricIndex)
		}
	})

	t.Run("filter_true_fabricIndex_zero_is_pase_path", func(t *testing.T) {
		t.Parallel()
		// fabricIndex==0 with filtered=true represents a PASE session.
		// matter.js treats this as unfiltered. Our implementation
		// preserves the raw values; the consumer (MatterReadFiltered)
		// is responsible for treating fabricIndex==0 as unfiltered.
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, FabricFiltered: true})
		filtered, fabricIndex := contract.SubjectOf(ctx).FabricFiltered, contract.SubjectOf(ctx).Fabric
		if !filtered {
			t.Errorf("filtered: got false, want true")
		}
		if fabricIndex != 0 {
			t.Errorf("fabricIndex: got %d, want 0", fabricIndex)
		}
	})
}
