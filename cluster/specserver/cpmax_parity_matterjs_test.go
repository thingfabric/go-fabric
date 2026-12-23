// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestCpMaxParity: a string constraint with a codepoint bound ("max
// 128{32}", Actions ActionStruct.Name) refuses more codepoints than it
// states after the length check, as matter.js
// packages/node/src/behavior/state/validation/constraint.ts:217-236 at
// effbe2151 does.
func TestCpMaxParity(t *testing.T) {
	t.Parallel()
	inst := &Elements{def: &spec.Cluster{Name: "T"}}
	typ := spec.Type{Name: "string", Kind: spec.KindString}
	c := spec.Constraint{Text: "max 128{32}", Max: &spec.Bound{Int: 128}, CpMax: 32}
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{strings.Repeat("a", 32), true},
		{strings.Repeat("a", 33), false},
		{strings.Repeat("語", 32), true},
		{strings.Repeat("語", 33), false},
		{strings.Repeat("a", 129), false},
	} {
		_, why := inst.checkLength(typ, c, tc.value, nil)
		if (why == "") != tc.ok {
			t.Errorf("%d codepoints / %d bytes: %q, want ok %v", len([]rune(tc.value)), len(tc.value), why, tc.ok)
		}
	}
}
