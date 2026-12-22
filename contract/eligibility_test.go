// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestEligibilityStateString: every state has its own stable token, and a
// value outside the set reads as unknown.
func TestEligibilityStateString(t *testing.T) {
	t.Parallel()
	for s, want := range map[contract.EligibilityState]string{
		contract.EligibilityMappable:   "mappable",
		contract.EligibilityPartial:    "partially_mappable",
		contract.EligibilityUnmappable: "unmappable",
		contract.EligibilityState(99):  "unknown",
	} {
		if got := s.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", s, got, want)
		}
	}
}
