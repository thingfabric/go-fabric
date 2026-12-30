// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestDefinitionsHaveTheVersionsRevisions holds the two generated tables of
// a cluster to each other in every served version: its definition states the
// revision the version's profile does, and a cluster the version does not
// have has no definition in it.
func TestDefinitionsHaveTheVersionsRevisions(t *testing.T) {
	t.Parallel()
	for _, p := range schema.VersionProfiles() {
		held := 0
		for id, name := range versiontest.Profile().Clusters() {
			def := spec.DefinitionsOf(p).Cluster(id)
			if def == nil {
				continue // a cluster without a definition package
			}
			held++
			if want, ok := p.ClusterRevision(id); !ok || def.Revision != want || def.ID != id {
				t.Errorf("Matter %s: the definition of %s (0x%04X) is 0x%04X at revision %d, the profile has %d (known: %t)", p.Line(), name, id, def.ID, def.Revision, want, ok)
			}
		}
		if held < 100 {
			t.Errorf("Matter %s: %d definitions held, want at least 100", p.Line(), held)
		}
	}
}
