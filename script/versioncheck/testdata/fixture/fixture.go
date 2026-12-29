// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture holds what script/versioncheck judges: comparisons of a
// version in every shape, and the readings of one it lets pass.
package fixture

import (
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

type peer struct{ SpecificationVersion *uint32 }

func comparesConstant(v surface.Version) bool { return v == surface.Matter16 }

func comparesContained(v surface.Version) bool { return slices.Contains([]surface.Version{"1.6"}, v) }

func comparesConverted(v surface.Version) bool { return string(v) == "1.6" }

func comparesClusterRevision(p *schema.VersionProfile) bool {
	rev, _ := p.ClusterRevision(6)
	return rev >= 7
}

func comparesDefinitionRevision(def *spec.Cluster) bool { return def.Revision > 6 }

func comparesDefinitions(a, b *spec.Cluster) bool { return a == b }

func comparesDeviceTypeRevision(p *schema.VersionProfile) bool {
	if rev, ok := p.DeviceTypeRevision(0x0100); ok {
		return rev == 4
	}
	return false
}

func comparesLevel(l schema.Level) bool { return l < "1.5" }

func comparesLevelSet(s schema.LevelSet) bool { return s.Has("1.5") }

func comparesLine(p *schema.VersionProfile) bool { return versiondef.Line(p, "a test") == "1.6" }

func comparesPeer(p peer) bool { return *p.SpecificationVersion >= 0x01050000 }

func comparesProfile(p *schema.VersionProfile) bool { return p.DataModelRevision() > 20 }

func comparesRevision(r datatype.InteractionModelRevision) bool { return r >= 14 }

func comparesSwitched(v surface.Version) int {
	switch v {
	case surface.Matter16:
		return 1
	default:
		return 0
	}
}

func comparesTypeRevision(t device.Type) bool { return t.Revision < 4 }

func readsElement(def *spec.Cluster) bool {
	return def != nil && def.Revision != 0 && def.Attribute(0x4001) != nil
}

func readsPresence(v surface.Version, p peer, r datatype.InteractionModelRevision) bool {
	return v != "" && p.SpecificationVersion != nil && r != 0
}

func readsProfile(p *schema.VersionProfile) (uint32, uint16) {
	return p.SpecificationVersion(), p.DataModelRevision()
}

var _ = []any{
	comparesConstant, comparesContained, comparesConverted, comparesLevel, comparesLevelSet, comparesPeer,
	comparesProfile, comparesRevision, comparesSwitched, comparesClusterRevision, comparesDefinitionRevision, comparesDefinitions,
	comparesDeviceTypeRevision, comparesLine, comparesTypeRevision, readsElement, readsPresence, readsProfile,
}
