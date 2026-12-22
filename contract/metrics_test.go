// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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

// TestMetricAttributeKeys: only the bounded keys (fabric index, session
// type) are metric attributes; each labelled name lists each key once; a
// name outside the set carries none.
func TestMetricAttributeKeys(t *testing.T) {
	t.Parallel()
	bounded := map[string]bool{contract.TraceFabricIndex: true, contract.TraceSessionType: true}
	labelled := 0
	for _, name := range contract.MetricNames() {
		keys := contract.MetricAttributeKeys(name)
		seen := map[string]bool{}
		for _, k := range keys {
			if !bounded[k] || seen[k] {
				t.Errorf("%s: key %q unbounded or listed twice (%v)", name, k, keys)
			}
			seen[k] = true
		}
		if len(keys) > 0 {
			labelled++
		}
	}
	if labelled != 5 {
		t.Errorf("%d names carry attributes, want the five of the table", labelled)
	}
	if keys := contract.MetricAttributeKeys("custom.name"); keys != nil {
		t.Errorf("a name outside the set carries %v", keys)
	}
}
