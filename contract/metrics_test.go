// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestMetricNames: the named set lists each name once, none empty.
func TestMetricNames(t *testing.T) {
	t.Parallel()
	names := contract.MetricNames()
	if len(names) == 0 {
		t.Fatal("MetricNames is empty")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" || seen[n] {
			t.Errorf("name %q empty or listed twice", n)
		}
		seen[n] = true
	}
	if !seen[contract.MetricSessionsOpen] || !seen[contract.MetricICDCheckInsMissed] {
		t.Errorf("MetricNames %v leaves out a named metric", names)
	}
}
