// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/parity/preview"
)

// TestWithheldFeaturesAreRefused: a definition names each feature the list of
// its version withholds and has it nowhere else, and a selection with one is
// refused by name and with the reason. The version before has none.
func TestWithheldFeaturesAreRefused(t *testing.T) {
	t.Parallel()
	next := versiontest.NextProfile()
	want, err := preview.WithheldFeatures(next.Line())
	if err != nil || len(want) == 0 {
		t.Fatalf("%d withheld features: %v", len(want), err)
	}
	named, ids := 0, map[string]datatype.ClusterID{}
	for id, name := range next.Clusters() {
		ids[name] = id
		def := spec.DefinitionsOf(next).Cluster(id)
		named += len(def.Withheld)
		if before := spec.DefinitionsOf(versiontest.Profile()).Cluster(id); before != nil && len(before.Withheld) != 0 {
			t.Errorf("Matter %s withholds of %s: %+v", versiontest.Current, name, before.Withheld)
		}
	}
	if named != len(want) {
		t.Errorf("the definitions name %d withheld features, the list has %d", named, len(want))
	}
	for _, w := range want {
		id, ok := ids[w.Cluster]
		if !ok {
			t.Errorf("no cluster %s", w.Cluster)
			continue
		}
		def := spec.DefinitionsOf(next).Cluster(id)
		if def.FeatureMask()&(1<<w.Bit) != 0 {
			t.Errorf("%s defines the withheld feature %s", w.Cluster, w.Name)
		}
		err := spec.CheckFeatures(def, 1<<w.Bit)
		if !errors.Is(err, spec.ErrFeatureWithheld) || !errors.Is(err, spec.ErrUnknownFeature) ||
			!strings.Contains(err.Error(), w.Cluster+" "+w.Name) || !strings.Contains(err.Error(), w.Reason) {
			t.Errorf("%s %s: %v", w.Cluster, w.Name, err)
		}
	}
	if err := spec.CheckFeatures(spec.DefinitionsOf(next).Cluster(0x0006), 1<<30); !errors.Is(err, spec.ErrUnknownFeature) || errors.Is(err, spec.ErrFeatureWithheld) {
		t.Errorf("a bit of no feature: %v", err)
	}
}
