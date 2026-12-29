// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"fmt"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/canonical"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestDefinitionDigests holds every cluster definition of Matter 1.6 to the
// digest recorded before the definitions were kept by version (ADR 0039): a
// version beside it moves none of them. A digest that differs is a
// definition that changed: the record is written anew only with a snapshot
// that changes what 1.6 states, never to make this test pass.
func TestDefinitionDigests(t *testing.T) {
	t.Parallel()
	got := map[string]string{}
	for id, name := range schema.Clusters() {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(id)
		if def == nil {
			t.Errorf("no definition of %s (0x%04X)", name, id)
			continue
		}
		got[fmt.Sprintf("0x%04X %s", id, name)] = canonical.Digest(def)
	}
	record, err := os.ReadFile("testdata/definitions-1.6.tsv")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range canonical.Differences(string(record), got) {
		t.Error(d)
	}
}
