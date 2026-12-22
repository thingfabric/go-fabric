// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Kill tests for the C4 survivors in the command-field decoders and the
// small lookups beside them: fields_reader_groupkeys.go, fields_reader_scenes.go,
// element_qualities.go and case_seam.go (phase 8 wave 2b, #602, decision
// 692).

package bridge

import (
	"testing"
)

// TestAttributeFixedOfAnUnknownClusterW2B2b: a cluster with no definition
// has no fixed attribute. Kills element_qualities.go:41 (guard off).
func TestAttributeFixedOfAnUnknownClusterW2B2b(t *testing.T) {
	t.Parallel()
	if (specElementQualities{}).AttributeFixed(0xFFF1FC99, 0) {
		t.Fatal("an attribute of an unknown cluster is fixed")
	}
}
