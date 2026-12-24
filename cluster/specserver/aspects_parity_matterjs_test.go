// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// TestConstraintValuesParityMatterJS mirrors the value tests of
// packages/model/test/aspects/ConstraintTest.ts:23-87 at effbe2151
// ("accepts"/"rejects" over "0", "4", "-4", "min 4", "max 4" and
// "4 to 44"), judged by a definition's CheckValue. The bigint value tests
// at and beyond 2^53 have no case here; TestBoundExactArithmetic holds the
// exact integer bounds.
func TestConstraintValuesParityMatterJS(t *testing.T) {
	t.Parallel()
	b := func(n int64) *spec.Bound { return &spec.Bound{Int: n} }
	i64 := spec.Type{Kind: spec.KindInt, Bits: 64}
	def := &spec.Cluster{ID: 0xFFF1_FC34, Name: "Constraint", Revision: 1, Attributes: []spec.Attribute{
		rw(0, "Zero", i64, spec.Quality{}, spec.Constraint{Text: "0", Value: b(0)}),
		rw(1, "Four", i64, spec.Quality{}, spec.Constraint{Text: "4", Value: b(4)}),
		rw(2, "MinusFour", i64, spec.Quality{}, spec.Constraint{Text: "-4", Value: b(-4)}),
		rw(3, "Min", i64, spec.Quality{}, spec.Constraint{Text: "min 4", Min: b(4)}),
		rw(4, "Max", i64, spec.Quality{}, spec.Constraint{Text: "max 4", Max: b(4)}),
		rw(5, "Range", i64, spec.Quality{}, spec.Constraint{Text: "4 to 44", Min: b(4), Max: b(44)}),
	}}
	inst := mustInstance(t, def, 0)
	for _, c := range []struct {
		attr  datatype.AttributeID
		value int64
		ok    bool
	}{
		{0, 0, true},
		{0, 1, false},
		{1, 4, true},
		{1, 3, false},
		{2, -4, true},
		{2, 4, false},
		{3, 5, true},
		{3, 4, true},
		{3, 3, false},
		{4, 3, true},
		{4, 4, true},
		{4, 5, false},
		{5, 3, false},
		{5, 4, true},
		{5, 24, true},
		{5, 44, true},
		{5, 45, false},
	} {
		_, err := inst.CheckValue(c.attr, c.value, nil)
		if (err == nil) != c.ok {
			t.Errorf("%q against %d: %v, want ok %t", def.Attributes[c.attr].Constraint.Text, c.value, err, c.ok)
		}
	}
}
