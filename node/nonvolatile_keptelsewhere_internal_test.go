// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestKeptElsewhereNamesNonVolatileAttributes: every entry of
// keptElsewhere is a nonvolatile attribute of the schema and of its
// generated definition, which the persister does not keep, and every
// cluster of keptElsewhereClusters is a cluster of the schema with a
// nonvolatile attribute, none of which the persister keeps, so no entry
// names something that is not there. Binding, GroupKeyMap and
// DefaultOTAProviders are fabric-scoped, which nonVolatileKept leaves out
// on its own; they stay in keptElsewhere to name the store that keeps
// them.
func TestKeptElsewhereNamesNonVolatileAttributes(t *testing.T) {
	t.Parallel()
	for ca := range keptElsewhere {
		if _, ok := versiontest.Profile().AttributeName(ca.cluster, ca.attribute); !ok {
			t.Errorf("keptElsewhere 0x%04X/0x%04X: no such attribute in the schema", ca.cluster, ca.attribute)
			continue
		}
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(ca.cluster)
		if def == nil {
			t.Errorf("keptElsewhere 0x%04X/0x%04X: no generated definition of the cluster", ca.cluster, ca.attribute)
			continue
		}
		if a := def.Attribute(ca.attribute); a == nil || !a.Quality.NonVolatile {
			t.Errorf("keptElsewhere 0x%04X/0x%04X: not a nonvolatile attribute of the definition", ca.cluster, ca.attribute)
		}
		if nonVolatileKept(spec.DefinitionsOf(versiontest.Profile()), ca.cluster, ca.attribute) {
			t.Errorf("keptElsewhere 0x%04X/0x%04X: still kept by the persister", ca.cluster, ca.attribute)
		}
	}
	for c := range keptElsewhereClusters {
		if _, ok := versiontest.Profile().ClusterName(c); !ok {
			t.Errorf("keptElsewhereClusters 0x%04X: no such cluster in the schema", c)
			continue
		}
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(c)
		if def == nil {
			t.Errorf("keptElsewhereClusters 0x%04X: no generated definition", c)
			continue
		}
		found := false
		for _, a := range def.Attributes {
			if a.Quality.NonVolatile {
				found = true
				if nonVolatileKept(spec.DefinitionsOf(versiontest.Profile()), c, a.ID) {
					t.Errorf("keptElsewhereClusters 0x%04X: attribute 0x%04X still kept by the persister", c, a.ID)
				}
			}
		}
		if !found {
			t.Errorf("keptElsewhereClusters 0x%04X: no nonvolatile attribute", c)
		}
	}
}

// TestKeptListsHaveADecoder: a stored list without a generated decoder is
// restored entry by entry, which only a server with a Restorer of its own
// turns into the type it serves. The lists the persister keeps have one, but
// for those named here, whose server does.
func TestKeptListsHaveADecoder(t *testing.T) {
	t.Parallel()
	restored := map[string]bool{"CameraAvStreamManagement.StreamUsagePriorities": true}
	for clusterID := range versiontest.Profile().Clusters() {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(clusterID)
		if def == nil {
			continue
		}
		for i := range def.Attributes {
			a := &def.Attributes[i]
			if a.Type.Kind == spec.KindList && a.Decode == nil && nonVolatileKept(spec.DefinitionsOf(versiontest.Profile()), clusterID, a.ID) && !restored[def.Name+"."+a.Name] {
				t.Errorf("%s.%s: no decoder, and no server is named that restores it", def.Name, a.Name)
			}
		}
	}
}
