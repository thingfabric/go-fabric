// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"iter"
	"maps"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
)

// The generated tables of clusters.go and devicetypes.go are unexported:
// a table of the pin is no API a caller may change (#19). Callers read them
// through the accessors below; the slices those return are copies.

// Clusters yields every cluster of the snapshot, its id and its canonical
// matter.js name, in ascending id order.
func Clusters() iter.Seq2[datatype.ClusterID, string] {
	return sortedSeq(clusterNames)
}

// DeviceTypes yields every device type of the snapshot, its id and its
// canonical matter.js name, in ascending id order.
func DeviceTypes() iter.Seq2[datatype.DeviceTypeID, string] {
	return sortedSeq(deviceTypeNames)
}

// sortedSeq yields m's entries in ascending key order.
func sortedSeq[K ~uint32, V any](m map[K]V) iter.Seq2[K, V] {
	return func(yield func(K, V) bool) {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if !yield(k, m[k]) {
				return
			}
		}
	}
}

// DeviceTypeServerClusters returns the clusters the Matter Device Library
// specifies for deviceType as SERVER clusters, conformance X excluded, in
// the snapshot's order, and whether the snapshot lists server clusters for
// the device type at all. The slice is a copy: changing it changes no
// table.
func DeviceTypeServerClusters(deviceType datatype.DeviceTypeID) ([]datatype.ClusterID, bool) {
	ids, ok := deviceTypeServerClusters[deviceType]
	return slices.Clone(ids), ok
}

// DeviceTypeMandatoryServerClusters returns the server clusters the Matter
// Device Library makes unconditionally mandatory for deviceType
// (conformance exactly M), and whether the snapshot lists any. The slice
// is a copy: changing it changes no table.
func DeviceTypeMandatoryServerClusters(deviceType datatype.DeviceTypeID) ([]datatype.ClusterID, bool) {
	ids, ok := deviceTypeMandatoryServerClusters[deviceType]
	return slices.Clone(ids), ok
}

// ClusterRevision returns the matter.js HEAD revision for the given cluster
// id, or (0, false) if the cluster is not present in the snapshot.
//
// Mirrors matter.js packages/model/src/standard/elements/<name>.element.ts
// ClusterRevision attribute defaults.
func ClusterRevision(id datatype.ClusterID) (uint16, bool) {
	rev, ok := clusterRevisions[id]
	return rev, ok
}

// ClusterName returns the canonical matter.js cluster name for the given id,
// or ("", false) if the cluster is not present in the snapshot.
func ClusterName(id datatype.ClusterID) (string, bool) {
	name, ok := clusterNames[id]
	return name, ok
}

// DeviceTypeRevision returns the matter.js HEAD revision for the given
// device-type id, or (0, false) if the device type is not present in the
// snapshot.
//
// This is the codegen'd counterpart of endpoint.deviceTypeRevision: callers
// that need to advertise a device-type revision in Descriptor.DeviceTypeList
// should prefer this function so updates to the matter.js snapshot propagate
// automatically on the next `go generate ./schema/...` run.
//
// Mirrors matter.js packages/node/src/devices/<name>.ts revision fields.
func DeviceTypeRevision(id datatype.DeviceTypeID) (uint16, bool) {
	rev, ok := deviceTypeRevisions[id]
	return rev, ok
}

// DeviceTypeName returns the canonical matter.js device-type name for the
// given id, or ("", false) if the device type is not present in the snapshot.
func DeviceTypeName(id datatype.DeviceTypeID) (string, bool) {
	name, ok := deviceTypeNames[id]
	return name, ok
}

// DeviceTypeAllowsServerCluster reports whether the Matter Device Library
// permits clusterID to be mounted as a SERVER cluster on an endpoint whose
// primary device type is deviceType, and whether deviceType is known at all.
//
// A cluster the device type specifies only as a CLIENT requirement is NOT
// permitted: a client requirement means the type consumes that cluster from
// another endpoint. Thermostat (0x0301) is the canonical case — it names
// TemperatureMeasurement and RelativeHumidityMeasurement as clientCluster, so
// a thermostat that serves either is non-conformant even though the cluster
// appears in its requirement list.
//
// Callers must distinguish the two return values: an unknown device type
// (known=false) means the snapshot cannot answer the question, which is not
// the same as a definite "no".
func DeviceTypeAllowsServerCluster(deviceType datatype.DeviceTypeID, clusterID datatype.ClusterID) (allowed, known bool) {
	ids, ok := deviceTypeServerClusters[deviceType]
	if !ok {
		return false, false
	}
	if slices.Contains(ids, clusterID) {
		return true, true
	}
	return false, true
}

// DeviceTypeRequiresServerCluster reports whether the Matter Device Library
// makes clusterID an unconditionally mandatory server cluster of
// deviceType (conformance M) — a cluster matter.js mounts on every
// endpoint of that type by default (packages/node/src/devices/<name>.ts,
// `requirements.server.mandatory`). An unknown device type requires
// nothing.
func DeviceTypeRequiresServerCluster(deviceType datatype.DeviceTypeID, clusterID datatype.ClusterID) bool {
	return slices.Contains(deviceTypeMandatoryServerClusters[deviceType], clusterID)
}

// globalAttributeNames names the global attributes every cluster carries
// (Matter Core §7.13). parity/schema.json lists FeatureMap and
// ClusterRevision under each cluster but none of the id lists, which
// matter.js models once as global elements: GeneratedCommandList
// (generated-command-list.element.ts:14), AcceptedCommandList
// (accepted-command-list.element.ts:14), EventList (event-list.element.ts:12,
// conformance D), AttributeList (attribute-list.element.ts:13), FeatureMap
// (feature-map.element.ts:13) and ClusterRevision
// (cluster-revision.element.ts:13), all under
// packages/model/src/standard/elements/ at effbe2151.
var globalAttributeNames = map[datatype.AttributeID]string{
	0xFFF8: "GeneratedCommandList",
	0xFFF9: "AcceptedCommandList",
	0xFFFA: "EventList",
	0xFFFB: "AttributeList",
	0xFFFC: "FeatureMap",
	0xFFFD: "ClusterRevision",
}

// AttributeName returns the matter.js name of a cluster's attribute — a
// global attribute (AttributeList, FeatureMap, …) for any cluster id — or
// ("", false) for an attribute the snapshot does not name.
func AttributeName(cluster datatype.ClusterID, attribute datatype.AttributeID) (string, bool) {
	if name, ok := attributeNames[cluster][attribute]; ok {
		return name, true
	}
	name, ok := globalAttributeNames[attribute]
	return name, ok
}

// AttributeOrder returns the place of attribute among the attributes of
// cluster in the order matter.js serves them in a wildcard read (0 first),
// or (0, false) when that order does not list it. For a cluster the
// snapshot defines, the order is its model's members as matter.js's
// Scope.membersOf yields them (attributeOrder in parity/schema.json): the
// cluster's own attributes in definition order — ClusterRevision and
// FeatureMap first where the model defines them — then the global
// attributes it does not define. For a cluster the snapshot does not
// define (a host's own), it is the global attributes in the order
// matter.js appends them to a model that defines none
// (globalAttributeOrder). An attribute of the cluster the order does not
// list — a vendor attribute, a host cluster's own — has no place here.
func AttributeOrder(cluster datatype.ClusterID, attribute datatype.AttributeID) (int, bool) {
	if order, ok := attributeOrder[cluster]; ok {
		rank, listed := order[attribute]
		return rank, listed
	}
	rank, ok := globalAttributeOrder[attribute]
	return rank, ok
}

// CommandName returns the matter.js name of a cluster's request command —
// one a client invokes, as AcceptedCommandList lists it — or ("", false)
// for a command the snapshot does not name. A response command's id lives
// in its own space: [ResponseCommandName].
func CommandName(cluster datatype.ClusterID, command datatype.CommandID) (string, bool) {
	name, ok := commandNames[cluster][command]
	return name, ok
}

// ResponseCommandName returns the matter.js name of a cluster's response
// command — one a server answers with, as GeneratedCommandList lists it —
// or ("", false) for a response the snapshot does not name.
func ResponseCommandName(cluster datatype.ClusterID, command datatype.CommandID) (string, bool) {
	name, ok := responseCommandNames[cluster][command]
	return name, ok
}

// EventName returns the matter.js name of a cluster's event, or ("", false)
// for an event the snapshot does not name.
func EventName(cluster datatype.ClusterID, event datatype.EventID) (string, bool) {
	name, ok := eventNames[cluster][event]
	return name, ok
}
