// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package moved

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

func TestSince(t *testing.T) {
	t.Parallel()
	one, two := uint8(1), uint8(1)
	before := State{{1, []uint32(nil)}, {2, &one}, {3, []uint32{1}}, {4, (*uint8)(nil)}, {5, "a"}}
	same := State{{1, []uint32{}}, {2, &two}, {3, []uint32{1}}, {4, (*uint8)(nil)}, {5, "a"}}
	if got := same.Since(before); got != nil {
		t.Errorf("equal values: %v moved", got)
	}
	next := State{{1, []uint32{}}, {2, (*uint8)(nil)}, {3, []uint32{1, 2}}, {4, &one}, {5, "a"}}
	if got := next.Since(before); !slices.Equal(got, []datatype.AttributeID{2, 3, 4}) {
		t.Errorf("moved %v, want 2, 3 and 4", got)
	}
}
