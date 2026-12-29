// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// refusal is what f panics with, "" when it returns.
func refusal(f func()) (msg string) {
	defer func() { msg, _ = recover().(string) }()
	f()
	return ""
}

// TestRegisterPanicsOnADuplicate holds Register to database/sql.Register's
// rule: a second, different definition under a cluster id already
// registered is a programming error and panics, and so is a vendor
// definition under the id of a cluster the Matter versions define, so
// neither is replaced for the whole process unnoticed. Registering the
// definition already held is a no-op.
func TestRegisterPanicsOnADuplicate(t *testing.T) {
	t.Parallel()
	definitions := spec.DefinitionsOf(versiontest.Profile())
	vendor := &spec.Cluster{ID: 0xFFF1FC71, Name: "Duplicated"}
	spec.Register(vendor)
	spec.Register(vendor)
	other := *vendor
	if msg := refusal(func() { spec.Register(&other) }); !strings.Contains(msg, "registered twice") {
		t.Errorf("another definition under a held id: panic %q, want one naming the duplicate", msg)
	}
	if definitions.Cluster(vendor.ID) != vendor {
		t.Error("the refused registration replaced the held definition")
	}

	generated := *rvcrunmode.Definition(versiontest.Profile())
	if msg := refusal(func() { spec.Register(&generated) }); !strings.Contains(msg, "the Matter versions define it") {
		t.Errorf("a vendor definition of a generated cluster: panic %q", msg)
	}
	if msg := refusal(func() { spec.RegisterVersions(rvcrunmode.ClusterID, rvcrunmode.Definition) }); !strings.Contains(msg, "registered twice") {
		t.Errorf("a generated cluster stated twice: panic %q", msg)
	}
	if definitions.Cluster(rvcrunmode.ClusterID) != rvcrunmode.Definition(versiontest.Profile()) {
		t.Error("the refused registration replaced the generated definition")
	}
}

// TestDefinitionsByVersion: a set holds what its version defines and every
// vendor cluster; without a version there is no set, and nothing is asked
// of one that is missing.
func TestDefinitionsByVersion(t *testing.T) {
	t.Parallel()
	const byVersion = 0xFFF1FC72
	current := &spec.Cluster{ID: byVersion, Name: "Current"}
	spec.RegisterVersions(byVersion, func(p *schema.VersionProfile) *spec.Cluster {
		if p == versiontest.Preview() {
			return nil
		}
		return current
	})
	vendor := &spec.Cluster{ID: 0xFFF1FC73, Name: "Vendor"}
	spec.Register(vendor)
	of, preview := spec.DefinitionsOf(versiontest.Profile()), spec.DefinitionsOf(versiontest.Preview())
	if of != spec.DefinitionsOf(versiontest.Profile()) || of == preview {
		t.Error("a version has one set of its own")
	}
	if of.Cluster(byVersion) != current || preview.Cluster(byVersion) != nil {
		t.Errorf("a cluster of one version: %v in it, %v in the other", of.Cluster(byVersion), preview.Cluster(byVersion))
	}
	if of.Cluster(vendor.ID) != vendor || preview.Cluster(vendor.ID) != vendor {
		t.Error("a vendor cluster belongs to every version")
	}
	if of.Cluster(0xFFF1FC74) != nil {
		t.Error("a cluster nothing stated has a definition")
	}
	for name, f := range map[string]func(){
		"no version":             func() { spec.DefinitionsOf(nil) },
		"no set":                 func() { (*spec.Definitions)(nil).Cluster(byVersion) },
		"a generated definition": func() { rvcrunmode.Definition(nil) },
	} {
		if msg := refusal(f); !strings.Contains(msg, "without a Matter version") {
			t.Errorf("%s: panic %q, want the wiring fault named", name, msg)
		}
	}
}
