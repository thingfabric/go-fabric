// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Kill tests for the C4 survivors in the command-field decoders and the
// small lookups beside them: fields_reader_groupkeys.go, fields_reader_scenes.go,
// element_qualities.go and case_seam.go (phase 8 wave 2b, #602, decision
// 692).

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
)

// TestAttributeFixedOfAnUnknownClusterW2B2b: a cluster with no definition
// has no fixed attribute. Kills element_qualities.go:41 (guard off).
func TestAttributeFixedOfAnUnknownClusterW2B2b(t *testing.T) {
	t.Parallel()
	if (specElementQualities{}).AttributeFixed(0xFFF1FC99, 0) {
		t.Fatal("an attribute of an unknown cluster is fixed")
	}
}

// TestCaseEstablishmentSeamRefusesANonAdapterW2B2b: the seam installs a
// completion only on a CASE adapter; anything else, a typed nil adapter
// included, is refused. Kills case_seam.go:16 (|| → &&).
func TestCaseEstablishmentSeamRefusesANonAdapterW2B2b(t *testing.T) {
	t.Parallel()
	fn := func(datatype.SessionID, bool) bool { return true }
	if bridgeseam.SetCaseEstablishmentCompletion((*CaseAdapter)(nil), fn) {
		t.Error("the seam accepted a nil *CaseAdapter")
	}
	if bridgeseam.SetCaseEstablishmentCompletion("not an adapter", fn) {
		t.Error("the seam accepted a value that is no *CaseAdapter")
	}
}
