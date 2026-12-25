// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"math"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// nullableCluster carries the nullable values of
// packages/types/test/tlv/TlvNullableTest.ts:101-156 and
// ("keeps the bound of a nullable type that states one",
// TlvOfModelTest.ts:256-268) at effbe2151.
var nullableCluster = func() *spec.Cluster {
	x := spec.Quality{Nullable: true}
	map8 := &spec.Bitmap{Name: "Map8", Bits: 8, Members: []spec.BitmapMember{{Name: "Lsb", Bit: 0, Width: 1}, {Name: "Msb", Bit: 7, Width: 1}}}
	map16 := &spec.Bitmap{Name: "Map16", Bits: 16, Members: []spec.BitmapMember{{Name: "Lsb", Bit: 0, Width: 1}, {Name: "Msb", Bit: 15, Width: 1}}}
	return &spec.Cluster{
		ID: 0xFFF1_FC33, Name: "Nullable", Revision: 1,
		Attributes: []spec.Attribute{
			rw(0, "U64", spec.Type{Kind: spec.KindUint, Bits: 64}, x, spec.Constraint{}),
			rw(1, "I64", spec.Type{Kind: spec.KindInt, Bits: 64}, x, spec.Constraint{}),
			rw(2, "U64Min5", spec.Type{Kind: spec.KindUint, Bits: 64}, x, spec.Constraint{Text: "min 5", Min: &spec.Bound{Int: 5}}),
			rw(3, "I64Bounded", spec.Type{Kind: spec.KindInt, Bits: 64}, x, spec.Constraint{Text: "-10000 to 10000", Min: &spec.Bound{Int: -10000}, Max: &spec.Bound{Int: 10000}}),
			rw(4, "Map8", spec.Type{Kind: spec.KindBitmap, Bits: 8, Bitmap: map8}, x, spec.Constraint{}),
			rw(5, "Map16", spec.Type{Kind: spec.KindBitmap, Bits: 16, Bitmap: map16}, x, spec.Constraint{}),
			rw(6, "Big", spec.Type{Kind: spec.KindUint, Bits: 64}, spec.Quality{}, spec.Constraint{}),
		},
	}
}()

// TestTlvNullableParityMatterJS mirrors
// packages/types/test/tlv/TlvNullableTest.ts:101-156 at effbe2151: a
// nullable integer reserves the sentinel of its type whatever its bound
// (the maximum of uint64, the minimum of int64), a bounded one admits the
// extremes it states, and a nullable bitmap reserves its most-significant
// bit (§ 7.19.1.2) — map8 bit 7, map16 bit 15. TlvOfModelTest.ts:256-268
// ("keeps the bound of a nullable type that states one") is the bounded
// int64 row. Not here: "reserves the sentinel of a type that states its own
// range as bigints" (TlvNullableTest.ts:116-126).
func TestTlvNullableParityMatterJS(t *testing.T) {
	t.Parallel()
	inst := mustInstance(t, nullableCluster, 0)
	for _, c := range []struct {
		name  string
		attr  datatype.AttributeID
		value any
		ok    bool
	}{
		{"refuses the maximum of an unbounded unsigned type", 0, uint64(math.MaxUint64), false},
		{"admits one below the maximum of an unbounded unsigned type", 0, uint64(math.MaxUint64 - 1), true},
		{"refuses the minimum of an unbounded signed type", 1, int64(math.MinInt64), false},
		{"admits one above the minimum of an unbounded signed type", 1, int64(math.MinInt64 + 1), true},
		{"reserves the sentinel of a type bounded away from it", 2, uint64(math.MaxUint64), false},
		{"admits the lower extreme a constrained type states", 3, int64(-10000), true},
		{"admits the upper extreme a constrained type states", 3, int64(10000), true},
		{"refuses past the extreme a constrained type states", 3, int64(10001), false},
		{"rejects map8 with the reserved MSB set", 4, uint8(0x80), false},
		{"accepts map8 with only lower bits set", 4, uint8(0x01), true},
		{"rejects map16 with the reserved MSB set", 5, uint16(0x8000), false},
		{"accepts map16 with only lower bits set", 5, uint16(0x0001), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := inst.CheckValue(c.attr, c.value, nil)
			if (err == nil) != c.ok {
				t.Fatalf("CheckValue(%d, %v) = %v, want ok %v", c.attr, c.value, err, c.ok)
			}
		})
	}
	// "admits the widest value the bound states" (TlvOfModelTest.ts:173-175):
	// a uint64 admits 2^64 - 2. matter.js's attribute states the bound 0 to
	// 2^64 - 2; Big states none, as spec.Bound holds an int64.
	if _, err := inst.CheckValue(6, uint64(math.MaxUint64-1), nil); err != nil {
		t.Errorf("CheckValue(Big, 2^64-2) = %v, want admitted", err)
	}
}
