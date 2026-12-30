// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"cmp"
	"context"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// descriptorClusterID is the Descriptor cluster (descriptor.element.ts,
// 0x001D); descriptorAttrDeviceTypeList its DeviceTypeList (0x0000).
const (
	descriptorClusterID          datatype.ClusterID   = 0x001D
	descriptorAttrDeviceTypeList datatype.AttributeID = 0x0000
)

// GlobalList reads a list-valued global attribute of srv — AttributeList,
// AcceptedCommandList or GeneratedCommandList — as the dispatcher serves
// it: the server's own answer, the dispatcher's synthesis
// (synthesizeGlobalRead) otherwise, in the order of [TopologyDispatcher.readOne]. A global
// list has one form: the AttributeList a []datatype.AttributeID, the
// command lists a []datatype.CommandID, as the dispatcher synthesizes
// them and the generated servers answer them. Nil when neither answers
// that form. version is the Matter version the server is served at, whose
// elements alone are listed.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func GlobalList(version *schema.VersionProfile, srv contract.ClusterServer, attrID datatype.AttributeID) []uint32 {
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	if !ok {
		v, ok = synthesizeGlobalRead(describe(version, srv), attrID)
	}
	if !ok {
		return nil
	}
	switch l := globalValue(version, srv, attrID, v).(type) {
	case []datatype.AttributeID:
		if attrID == spec.AttrAttributeList {
			return plainIDs(l)
		}
	case []datatype.CommandID:
		if attrID != spec.AttrAttributeList {
			return plainIDs(l)
		}
	}
	return nil
}

// plainIDs is ids as the plain 32-bit ids a global list carries.
func plainIDs[T ~uint32](ids []T) []uint32 {
	out := make([]uint32, len(ids))
	for i, id := range ids {
		out[i] = uint32(id)
	}
	return out
}

// typedIDs is ids as identifiers of type T.
func typedIDs[T ~uint32](ids []uint32) []T {
	if ids == nil {
		return nil
	}
	out := make([]T, len(ids))
	for i, id := range ids {
		out[i] = T(id)
	}
	return out
}

// ClusterSurface reads srv as a controller's wildcard read of it returns:
// its ClusterRevision and FeatureMap as the server answers them (0 when it
// answers none), its AttributeList, AcceptedCommandList and
// GeneratedCommandList through [GlobalList], and the events the dispatcher
// accepts an event path for ([contract.ClusterDescription]), all as far as version has them. Every list is
// a sorted copy. The surface snapshot and the wire read the same function,
// so they cannot disagree.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func ClusterSurface(version *schema.VersionProfile, srv contract.ClusterServer) surface.Cluster {
	c := surface.Cluster{
		ID:         srv.MatterDescribe().ID,
		FeatureMap: servedFeatureMap(version, srv),
		Attributes: sortedIDs[datatype.AttributeID](GlobalList(version, srv, spec.AttrAttributeList)),
		Accepted:   sortedIDs[datatype.CommandID](GlobalList(version, srv, spec.AttrAcceptedCommandList)),
		Generated:  sortedIDs[datatype.CommandID](GlobalList(version, srv, spec.AttrGeneratedCommandList)),
		Events:     []datatype.EventID{},
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); ok {
		c.Revision = uint16(uintOf(v)) //nolint:gosec // a ClusterRevision is a uint16
	}
	if events := describe(version, srv).Events; len(events) > 0 {
		c.Events = slices.Sorted(slices.Values(events))
	}
	return c
}

// SurfaceEndpoint is the surface of an endpoint with key that mounts
// servers at version: one [ClusterSurface] per cluster id — the first server of an
// id, as the dispatcher routes a path — ordered by id, and the device
// types the endpoint's Descriptor lists, in its order; none without a
// Descriptor among servers.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func SurfaceEndpoint(version *schema.VersionProfile, key string, servers []contract.ClusterServer) surface.Endpoint {
	ep := surface.Endpoint{Key: key}
	seen := map[datatype.ClusterID]bool{}
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		id := srv.MatterDescribe().ID
		if seen[id] {
			continue
		}
		if f := foreignIn(version, id); f != nil && f.Cluster {
			continue
		}
		seen[id] = true
		ep.Clusters = append(ep.Clusters, ClusterSurface(version, srv))
		if id != descriptorClusterID {
			continue
		}
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descriptorAttrDeviceTypeList); ok {
			if list, ok := v.([]descdef.DeviceTypeStruct); ok {
				for _, dt := range list {
					ep.DeviceTypes = append(ep.DeviceTypes, surface.DeviceTypeRef{ID: dt.DeviceType, Revision: dt.Revision})
				}
			}
		}
	}
	slices.SortStableFunc(ep.Clusters, func(a, b surface.Cluster) int { return cmp.Compare(a.ID, b.ID) })
	return ep
}

// RenderSourceKey renders an endpoint's StableKey as the endpoint
// identity: the rendering the assembler derives an endpoint's UniqueID
// from (renderSourceKey).
func RenderSourceKey(key SourceKey) string { return renderSourceKey(key) }

// sortedIDs is an ascending copy of ids as identifiers of type T; [] for
// none.
func sortedIDs[T ~uint32](ids []uint32) []T {
	out := make([]T, len(ids))
	for i, id := range ids {
		out[i] = T(id)
	}
	slices.Sort(out)
	return out
}

// uintOf reads an unsigned global attribute value of any integer type, a
// named one (a generated Feature) included; 0 for a value that is none.
func uintOf(v any) uint32 {
	switch x := v.(type) {
	case uint32:
		return x
	case uint16:
		return uint32(x)
	case uint8:
		return uint32(x)
	case uint64:
		return uint32(x) //nolint:gosec // the global attributes read here are at most 32 bits wide
	case int:
		if x < 0 {
			return 0
		}
		return uint32(x) //nolint:gosec // bounded by the attribute's type
	}
	if r := reflect.ValueOf(v); r.IsValid() && r.CanUint() {
		return uint32(r.Uint()) //nolint:gosec // as uint64 above
	}
	return 0
}
