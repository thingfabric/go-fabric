// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Types returns every generated device type of p's Matter version, by id,
// each a copy.
func Types(p *schema.VersionProfile) []*Type {
	set := typesAt(p)
	out := make([]*Type, len(set.all))
	for i, t := range set.all {
		out[i] = t.clone()
	}
	return out
}

// Lookup returns the generated device type of a device type id as p's Matter
// version states it, the id as the Descriptor's DeviceTypeList carries it (a
// 32-bit devtype-id), or (nil, false) for an id the version does not generate:
// an id above 0xFFFF, a manufacturer-specific or unknown one, one of another
// version, and a snapshot device type script/devicegen excludes (its excluded
// list, empty today). It reads the generated registry (types_gen.go), so a
// regeneration that commits a type makes Lookup find it.
//
// A client view resolves a remote endpoint's device type through it, as
// matter.js's ClientStructure resolves it through the model
// (packages/node/src/node/client/ClientStructure.ts:1029 at 2fc8945be,
// this.#node.matter.deviceTypes(dt.deviceType)).
func Lookup(p *schema.VersionProfile, id datatype.DeviceTypeID) (*Type, bool) {
	t := typeAt(p, id)
	return t, t != nil
}

// typeAt is a copy of the generated type of id at p's version, nil for none.
func typeAt(p *schema.VersionProfile, id datatype.DeviceTypeID) *Type {
	return typesAt(p).byID[id].clone()
}

// typeSet is what is generated of the device types of one Matter version. Its
// types are shared: an accessor hands out copies.
type typeSet struct {
	// all are the types, by id.
	all    []*Type
	byID   map[datatype.DeviceTypeID]*Type
	byName map[string]*Type
	// baseOptional are [baseOptionalServers], bridgedPowerSource
	// [bridgedPowerSourceServers].
	baseOptional, bridgedPowerSource []ClusterRequirement
}

// typeSets are the versions' sets, by profile, each built on its first use.
var typeSets sync.Map

// typesAt is the set of p's Matter version.
func typesAt(p *schema.VersionProfile) *typeSet {
	if set, ok := typeSets.Load(p); ok {
		return set.(*typeSet) //nolint:errcheck,forcetypeassert // the map's one value type
	}
	set, _ := typeSets.LoadOrStore(p, newTypeSet(p))
	return set.(*typeSet) //nolint:errcheck,forcetypeassert // the map's one value type
}

func newTypeSet(p *schema.VersionProfile) *typeSet {
	of := committedTypes(p)
	set := &typeSet{
		all:  make([]*Type, len(of)),
		byID: make(map[datatype.DeviceTypeID]*Type, len(of)), byName: make(map[string]*Type, len(of)),
	}
	for i, state := range of {
		t := state(p)
		t.Version = p
		set.all[i], set.byID[t.ID], set.byName[t.Name] = &t, &t, &t
	}
	set.baseOptional = baseOptionalServers(p)
	set.bridgedPowerSource = bridgedPowerSourceServers(set.byID[BridgedNodeID])
	return set
}
