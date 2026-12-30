// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cli

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// The global attributes resolve by name for any cluster, generated
// definition or not, and a report names them (matter.js Global.ts:17-24).
func TestGlobalAttributeNames(t *testing.T) {
	for _, tc := range []struct {
		path string
		id   uint32
		name string
	}{
		{"0/OnOff/FeatureMap", uint32(spec.AttrFeatureMap), "FeatureMap"},
		{"0/OnOff/clusterrevision", uint32(spec.AttrClusterRevision), "ClusterRevision"},
		{"0/0xFFF1FC00/AttributeList", uint32(spec.AttrAttributeList), "AttributeList"},
		{"1/OnOff/EventList", uint32(spec.AttrEventList), "EventList"},
		{"1/OnOff/AcceptedCommandList", uint32(spec.AttrAcceptedCommandList), "AcceptedCommandList"},
		{"1/OnOff/GeneratedCommandList", uint32(spec.AttrGeneratedCommandList), "GeneratedCommandList"},
	} {
		p, err := parsePath(tc.path)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		ap, a, err := p.attributePath()
		if err != nil || !ap.HasAttribute || ap.Attribute != datatype.AttributeID(tc.id) || a == nil || a.Name != tc.name {
			t.Fatalf("%s: %+v %v %v", tc.path, ap, a, err)
		}
		if name, _ := attributeName(spec.DefinitionsOf(versiontest.Profile()).Cluster(ap.Cluster), datatype.AttributeID(tc.id)); name != tc.name {
			t.Fatalf("%s: report name %q", tc.path, name)
		}
	}
	if _, a, err := mustPath(t, "0/OnOff/Bogus").attributePath(); err == nil || a != nil {
		t.Fatalf("Bogus resolved: %v %v", a, err)
	}
}

func mustPath(t *testing.T, s string) path {
	t.Helper()
	p, err := parsePath(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
