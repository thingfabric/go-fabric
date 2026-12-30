// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// TestAWithheldFeatureWithholdsTheDevice: a device that declares a feature the
// module withholds in its version is there and serves nothing; the error and
// the report name the feature and the reason. In a version without the feature
// the bit is an unknown one.
func TestAWithheldFeatureWithholdsTheDevice(t *testing.T) {
	t.Parallel()
	held := spec.DefinitionsOf(versiontest.NextProfile()).Cluster(ptdef.ClusterID).Withheld
	if len(held) != 1 || held[0].Name != "CIRC" || held[0].Reason == "" {
		t.Fatalf("withheld of PowerTopology: %+v", held)
	}
	decl := ptdef.Declare{Features: ptdef.FeatureNodeTopology | ptdef.Feature(held[0].Mask())}
	d, err := NewElectricalSensor(t.Context(), optionsAt("ElectricalSensor", versiontest.Next), decl)
	var w *surface.WithheldError
	if d == nil || !errors.Is(err, spec.ErrFeatureWithheld) || !errors.Is(err, surface.ErrWithheld) || !errors.As(err, &w) {
		t.Fatalf("%v, %v; want the withheld device", d, err)
	}
	if !strings.Contains(err.Error(), held[0].Reason) {
		t.Errorf("the error %q does not have the reason", err)
	}
	r := d.Surface()
	i := slices.IndexFunc(r.Decisions, func(d surface.Decision) bool { return d.Reason.Code == surface.ReasonWithheldAtVersion })
	if i < 0 || r.Decisions[i].Reason.Detail != held[0].Reason || r.Decisions[i].ID != held[0].Mask() || r.Decisions[i].Cluster != ptdef.ClusterID {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	if !slices.Equal(r.Withheld, []surface.Element{r.Decisions[i].Element}) || !slices.Equal(w.Elements, r.Withheld) {
		t.Errorf("withheld %+v, in the error %+v", r.Withheld, w.Elements)
	}
	if len(d.Servers()) != 0 || len(r.Effective.Endpoints) != 0 {
		t.Error("a withheld device serves something")
	}

	if d, err := NewElectricalSensor(t.Context(), optionsAt("ElectricalSensor", versiontest.Current), decl); d != nil || !errors.Is(err, spec.ErrUnknownFeature) || errors.Is(err, spec.ErrFeatureWithheld) {
		t.Errorf("at Matter %s: %v, %v; want ErrUnknownFeature alone", versiontest.Current, d, err)
	}
}

// TestNothingOfTheVersionBeforeIsMissing: every device type and every cluster
// of the current version is in the next one too, the types a device is built
// of and the definitions a controller reads a peer by, and none is served at a
// lower revision.
func TestNothingOfTheVersionBeforeIsMissing(t *testing.T) {
	t.Parallel()
	now, next := versiontest.Profile(), versiontest.NextProfile()
	types := Types(now)
	if len(types) == 0 {
		t.Fatal("the current version has no device type: the test compares nothing")
	}
	for _, ty := range types {
		if _, ok := Lookup(next, ty.ID); !ok {
			t.Errorf("Matter %s lacks the device type %s", next.Line(), ty.Name)
			continue
		}
		before, _ := now.DeviceTypeRevision(ty.ID)
		after, ok := next.DeviceTypeRevision(ty.ID)
		if !ok || after < before {
			t.Errorf("%s: revision %d after %d", ty.Name, after, before)
		}
	}
	clusters := 0
	for id, name := range now.Clusters() {
		clusters++
		def := spec.DefinitionsOf(next).Cluster(id)
		before, _ := now.ClusterRevision(id)
		after, ok := next.ClusterRevision(id)
		if !ok || def == nil {
			t.Errorf("Matter %s lacks the cluster %s", next.Line(), name)
			continue
		}
		if after < before || def.Revision != after {
			t.Errorf("%s: revision %d in the definition and %d in the table, after %d", name, def.Revision, after, before)
		}
	}
	if clusters == 0 {
		t.Error("the current version has no cluster: the test compares nothing")
	}
}
