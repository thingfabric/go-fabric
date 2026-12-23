// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestDecodeValueRefusesAnUnsignedBeyondInt64ForASignedType: the relaxed
// decode restates an unsigned element as signed only when int64 holds it;
// 2^63, unsigned-encoded for an int64 schema, stays unsigned and the strict
// decoder refuses it rather than wrapping it to a negative value.
func TestDecodeValueRefusesAnUnsignedBeyondInt64ForASignedType(t *testing.T) {
	t.Parallel()
	i64 := spec.Type{Kind: spec.KindInt, Bits: 64}
	if v, err := spec.DecodeValue(i64, wireNode(t, "070000000000000080")); err == nil {
		t.Errorf("DecodeValue = %v, want an error for 2^63 as int64", v)
	}
	if v, err := spec.DecodeValue(i64, wireNode(t, "07ffffffffffffff7f")); err != nil || v != int64(1<<63-1) {
		t.Errorf("DecodeValue = %v, %v; want MaxInt64", v, err)
	}
}
