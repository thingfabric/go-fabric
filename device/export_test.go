// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	mathbits "math/bits"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// InitialFor is initialFor for the external tests: the statements of the
// attributes New requires of the named type (initial_values_test.go).
func InitialFor(name string) []Declaration { return initialFor(name) }

// BuildFixture is build for the external tests: a device of the named type with its
// parts, as a host builds it; nil for a type no device is assembled of (noFixture).
func BuildFixture(t *testing.T, name string) *Device {
	t.Helper()
	if _, ok := noFixture[name]; ok {
		return nil
	}
	return build(t, typesAt(versiontest.Profile()).byName[name])
}

// BuildServing is a device of the named type that serves attribute id of the cluster as
// well, which its fixture leaves out: with the cluster mounted, the element selected and
// up to three features more than the fixture has, where the type takes them. An
// attribute that starts from no default gets initial. nil when none of these serves it.
func BuildServing(t *testing.T, name string, cluster *spec.Cluster, id datatype.AttributeID, initial []any) *Device {
	t.Helper()
	ty := typesAt(versiontest.Profile()).byName[name]
	if _, ok := ty.Server(cluster.ID); !ok {
		return nil
	}
	var own uint32
	if srv := BuildFixture(t, name).Server(cluster.ID); srv != nil {
		v, _ := srv.MatterRead(context.Background(), 0xFFFC)
		own, _ = v.(uint32)
	}
	bits := []uint32{0}
	for i := range cluster.Features {
		bits = append(bits, uint32(1)<<cluster.Features[i].Bit)
	}
	starts := []map[datatype.AttributeID]any{nil}
	for _, v := range initial {
		starts = append(starts, map[datatype.AttributeID]any{id: v})
	}
	for _, f := range featureSets(bits) {
		for _, sel := range []specserver.Selection{{}, {Attributes: []datatype.AttributeID{id}}} {
			for _, start := range starts {
				decl := clusterOption{decl: specserver.ClusterDeclaration{Cluster: cluster.ID, Features: own | f, HasFeatures: own|f != 0, Elements: sel, Initial: start}, mount: true}
				d, err := New(context.Background(), ty, testOptions(name), append(testWith(t, name), decl)...)
				if err != nil {
					continue
				}
				if srv := d.Server(cluster.ID); srv != nil {
					if _, ok := srv.MatterRead(context.Background(), id); ok {
						return d
					}
				}
			}
		}
	}
	return nil
}

// featureSets are the sets of up to three of bits.
func featureSets(bits []uint32) []uint32 {
	out := slices.Clone(bits)
	for i, a := range bits {
		for j, b := range bits[:i] {
			out = append(out, a|b)
			for _, c := range bits[:j] {
				out = append(out, a|b|c)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b uint32) int { return mathbits.OnesCount32(a) - mathbits.OnesCount32(b) })
	return slices.Compact(out)
}

// SurfaceOf is testSurfaceOf for the external tests.
func SurfaceOf(name string) surface.Policies { return testSurfaceOf(name) }
