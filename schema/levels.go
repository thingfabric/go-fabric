// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// Level is a specification level: a Matter revision matter.js has shipped
// a release for ("1.4", "1.4.1", "1.4.2", "1.5.1", "1.6.0", "1.6.1"). The
// table of what exists at each level (levels_gen.go) is generated from
// matter.js's tagged releases (parity/levels/<level>.json, ADR 0030
// decision 5), never from connectedhomeip's data model XML.
type Level string

// MaxLevels is how many levels a [LevelSet] holds.
const MaxLevels = 8

// Levels returns the levels, ascending, up to the newest patch of the newest
// version the module serves ([VersionProfiles]).
func Levels() []Level { return listedLevels(versionProfiles) }

// listedLevels is [Levels] for a module that serves these versions.
func listedLevels(served []*VersionProfile) []Level {
	out := slices.Clone(levels)
	for _, l := range previewLevels {
		if slices.ContainsFunc(served, func(p *VersionProfile) bool { return p.level == l }) {
			out = append(out, l)
		}
	}
	return out
}

// bitOf is the bit of l in a set, -1 for a level no table knows. A version in
// preview has its bit whether the module serves it or not.
func bitOf(l Level) int {
	if i := slices.Index(levels, l); i >= 0 {
		return i
	}
	if i := slices.Index(previewLevels, l); i >= 0 {
		return len(levels) + i
	}
	return -1
}

// LevelSet is a set of levels: bit i is Levels()[i], and the bits behind them
// are of versions in preview the module does not serve. A set, not a "since"
// revision: an element's history is not monotonic (Thermostat's SCH
// feature is in the 1.4.2 model and not in the 1.5.1 one).
type LevelSet uint8

// Has reports whether l is in s; false for a level nothing is known of.
func (s LevelSet) Has(l Level) bool {
	i := bitOf(l)
	return i >= 0 && s&(1<<i) != 0
}

// Levels returns the levels of s that [Levels] lists, ascending.
func (s LevelSet) Levels() []Level {
	var out []Level
	for _, l := range Levels() {
		if s.Has(l) {
			out = append(out, l)
		}
	}
	return out
}

// levelCluster is one cluster of the level table.
type levelCluster struct {
	levels     LevelSet
	revisions  [MaxLevels]uint16
	features   map[uint8]LevelSet
	attributes map[datatype.AttributeID]LevelSet
	// requestCommands and responseCommands are keyed by direction: one id
	// can name a request at one level and a response at another
	// (Thermostat 2).
	requestCommands  map[datatype.CommandID]LevelSet
	responseCommands map[datatype.CommandID]LevelSet
	events           map[datatype.EventID]LevelSet
}

// levelsOf is what the tables of the levels and of the versions in preview
// say together of one cluster; 0 without an entry.
func levelsOf(id datatype.ClusterID, get func(*levelCluster) LevelSet) LevelSet {
	var out LevelSet
	for _, table := range []map[datatype.ClusterID]*levelCluster{clusterLevels, previewClusterLevels} {
		if c := table[id]; c != nil {
			out |= get(c)
		}
	}
	return out
}

// DeviceTypeLevels returns the levels the device type exists at; 0 for
// one no level knows.
func DeviceTypeLevels(id datatype.DeviceTypeID) LevelSet {
	return deviceTypeLevels[id] | previewDeviceTypeLevels[id]
}

// ClusterLevels returns the levels the cluster exists at.
func ClusterLevels(id datatype.ClusterID) LevelSet {
	return levelsOf(id, func(c *levelCluster) LevelSet { return c.levels })
}

// ClusterFeatureLevels returns the levels the cluster's FeatureMap bit
// (its index, not its mask) exists at.
func ClusterFeatureLevels(cluster datatype.ClusterID, bit uint8) LevelSet {
	return levelsOf(cluster, func(c *levelCluster) LevelSet { return c.features[bit] })
}

// ClusterAttributeLevels returns the levels the cluster's attribute
// exists at; the global attributes are the cluster's own.
func ClusterAttributeLevels(cluster datatype.ClusterID, attr datatype.AttributeID) LevelSet {
	return levelsOf(cluster, func(c *levelCluster) LevelSet { return c.attributes[attr] })
}

// ClusterRequestCommandLevels returns the levels the cluster's request
// command id exists at — an accepted command; a response with the same id
// is not counted.
func ClusterRequestCommandLevels(cluster datatype.ClusterID, cmd datatype.CommandID) LevelSet {
	return levelsOf(cluster, func(c *levelCluster) LevelSet { return c.requestCommands[cmd] })
}

// ClusterResponseCommandLevels returns the levels the cluster's response
// command id exists at — a generated command; a request with the same id
// is not counted.
func ClusterResponseCommandLevels(cluster datatype.ClusterID, cmd datatype.CommandID) LevelSet {
	return levelsOf(cluster, func(c *levelCluster) LevelSet { return c.responseCommands[cmd] })
}

// ClusterEventLevels returns the levels the cluster's event exists at.
func ClusterEventLevels(cluster datatype.ClusterID, ev datatype.EventID) LevelSet {
	return levelsOf(cluster, func(c *levelCluster) LevelSet { return c.events[ev] })
}

// ClusterRevisionAt returns the cluster's ClusterRevision in the model of
// level l; false when the cluster or the level is unknown there. The
// served revision is always the pin's.
func ClusterRevisionAt(cluster datatype.ClusterID, l Level) (uint16, bool) {
	i := bitOf(l)
	table := clusterLevels
	if i >= len(levels) {
		table = previewClusterLevels
	}
	c := table[cluster]
	if c == nil || i < 0 || c.revisions[i] == 0 {
		return 0, false
	}
	return c.revisions[i], true
}
