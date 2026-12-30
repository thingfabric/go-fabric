// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
)

// Foreign is what a Matter version does not have of a cluster and another
// version the module holds the definitions of has. The version's tables state
// nothing of such an element, no privilege either, so the module serves none:
// not by its own server and not by a host's. The lists are ascending.
//
// A manufacturer's element is in no version and never foreign, and neither is
// a global attribute.
type Foreign struct {
	// Cluster is set when the version does not have the cluster at all; the
	// lists then hold everything it has elsewhere.
	Cluster bool
	// Features are FeatureMap bits.
	Features                          uint32
	Attributes                        []datatype.AttributeID
	RequestCommands, ResponseCommands []datatype.CommandID
	Events                            []datatype.EventID
}

// Foreign returns what p's version lacks of the cluster and another version
// has, nil when there is nothing. The value is shared: do not change it.
func (p *VersionProfile) Foreign(id datatype.ClusterID) *Foreign {
	p.facts()
	bit := bitOf(p.level)
	if bit < 0 {
		// A test's made-up version has the tables of the newest served one.
		bit = bitOf(versionProfiles[len(versionProfiles)-1].level)
	}
	return foreign()[bit][id]
}

// ForeignServer reports whether the device type lists the cluster as a server
// in another version the module holds the definitions of, and does not in p's.
func (p *VersionProfile) ForeignServer(deviceType datatype.DeviceTypeID, cluster datatype.ClusterID) bool {
	lists := func(p *VersionProfile) bool {
		_, ok := p.DeviceTypeClusterRequirement(deviceType, cluster, RequirementServerCluster)
		return ok
	}
	return !lists(p) && (slices.ContainsFunc(versionProfiles, lists) || slices.ContainsFunc(unservedProfiles, lists))
}

// foreign is every version's, by the bit of its level. A level below a
// version's newest patch is no version: what an older patch alone had is not
// foreign.
var foreign = sync.OnceValue(func() map[int]map[datatype.ClusterID]*Foreign {
	var bits []int
	var all LevelSet
	for _, ps := range [][]*VersionProfile{versionProfiles, unservedProfiles} {
		for _, p := range ps {
			bits = append(bits, bitOf(p.level))
			all |= 1 << bitOf(p.level)
		}
	}
	out := map[int]map[datatype.ClusterID]*Foreign{}
	for _, bit := range bits {
		lacks := func(s LevelSet) bool { return s&all != 0 && s&(1<<bit) == 0 }
		of := map[datatype.ClusterID]*Foreign{}
		for _, table := range []map[datatype.ClusterID]*levelCluster{clusterLevels, previewClusterLevels} {
			for id := range table {
				if f := foreignOf(id, lacks); f != nil {
					of[id] = f
				}
			}
		}
		out[bit] = of
	}
	return out
})

func foreignOf(id datatype.ClusterID, lacks func(LevelSet) bool) *Foreign {
	f := &Foreign{Cluster: lacks(ClusterLevels(id))}
	for bit := range uint8(32) {
		if lacks(ClusterFeatureLevels(id, bit)) {
			f.Features |= 1 << bit
		}
	}
	own := func(a datatype.AttributeID) bool { return a < 0xFFF8 || a > 0xFFFD }
	f.Attributes = foreignIDs(id, func(c *levelCluster) map[datatype.AttributeID]LevelSet { return c.attributes },
		func(a datatype.AttributeID) bool { return own(a) && lacks(ClusterAttributeLevels(id, a)) })
	f.RequestCommands = foreignIDs(id, func(c *levelCluster) map[datatype.CommandID]LevelSet { return c.requestCommands },
		func(x datatype.CommandID) bool { return lacks(ClusterRequestCommandLevels(id, x)) })
	f.ResponseCommands = foreignIDs(id, func(c *levelCluster) map[datatype.CommandID]LevelSet { return c.responseCommands },
		func(x datatype.CommandID) bool { return lacks(ClusterResponseCommandLevels(id, x)) })
	f.Events = foreignIDs(id, func(c *levelCluster) map[datatype.EventID]LevelSet { return c.events },
		func(x datatype.EventID) bool { return lacks(ClusterEventLevels(id, x)) })
	if !f.Cluster && f.Features == 0 && len(f.Attributes)+len(f.RequestCommands)+len(f.ResponseCommands)+len(f.Events) == 0 {
		return nil
	}
	return f
}

// foreignIDs are the ids of the cluster's tables that lacks holds of.
func foreignIDs[T ~uint32](cluster datatype.ClusterID, ids func(*levelCluster) map[T]LevelSet, lacks func(T) bool) []T {
	var out []T
	for _, table := range []map[datatype.ClusterID]*levelCluster{clusterLevels, previewClusterLevels} {
		if c := table[cluster]; c != nil {
			for id := range ids(c) {
				if lacks(id) {
					out = append(out, id)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
