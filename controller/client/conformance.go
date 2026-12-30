// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/schema"
)

// networkCommissioningClusterID is NetworkCommissioning, whose presence on
// the root decides CustomNetworkConfig for a remote node: the generated
// definition's id.
const networkCommissioningClusterID = networkcommissioning.ClusterID

// ConformanceStatus is the verdict of a [ConformanceReport].
type ConformanceStatus int

// Conformance statuses.
const (
	// ConformanceUnknown: nothing was judged — the endpoint is not on the
	// image, its Descriptor's DeviceTypeList or ServerList has not
	// arrived, or no device type it lists is in the model.
	ConformanceUnknown ConformanceStatus = iota
	// ConformanceIncomplete: what was judged conforms, but a server
	// cluster the ServerList names has no shape yet (or its FeatureMap,
	// AttributeList or AcceptedCommandList has not arrived): the node is
	// still being read.
	ConformanceIncomplete
	// ConformanceClean: every server requirement was judged and none is
	// violated.
	ConformanceClean
	// ConformanceViolated: a judged requirement is violated.
	ConformanceViolated
)

// String names the status.
func (s ConformanceStatus) String() string {
	switch s {
	case ConformanceIncomplete:
		return "incomplete"
	case ConformanceClean:
		return "clean"
	case ConformanceViolated:
		return "violated"
	default:
		return "unknown"
	}
}

// ConformanceReport is the device type validator's report for an endpoint
// of the image ([Endpoint.Conformance]).
type ConformanceReport struct {
	Status ConformanceStatus
	// Violations are the departures of the endpoint from the server-side,
	// composition and condition requirements of the device types it lists
	// and of Base, as endpoint.DeviceTypeTree.Check finds them: a
	// mandatory server cluster missing, a present cluster lacking a
	// mandatory feature, attribute or command (judged on the cluster's
	// reported FeatureMap, AttributeList and AcceptedCommandList, never on
	// values).
	Violations []DeviceTypeViolation
	// Clients are the client cluster requirements the Descriptor's
	// ClientList departs from — informational: they never make the status
	// violated.
	Clients []DeviceTypeViolation
	// Unjudged are the server clusters the ServerList names that were not
	// judged inside, in id order.
	Unjudged []datatype.ClusterID
}

// Conformance judges the endpoint's image against the device types its
// Descriptor lists, with the one validator the server side runs
// (endpoint.DeviceTypeTree over endpoint.DeviceTypeSubject — matter.js's
// DeviceTypeConformance over DeviceTypeFacts,
// packages/model/src/logic/device-types/DeviceTypeConformance.ts,
// DeviceTypeFacts.ts:16-69, which matter.js answers for a server node
// only). The whole image is the tree, so the endpoint's node scope decides
// its conditions.
//
// What the image cannot tell is not judged rather than failed: a cluster
// without a built shape ([Cluster.Ready] false) or without its FeatureMap,
// AttributeList or AcceptedCommandList is judged present but nothing
// inside it (Unjudged, and the status at best incomplete); an event
// requirement is judged only when the peer reports an EventList; no
// condition is stated for a remote endpoint. CustomNetworkConfig holds
// for a node whose root serves no NetworkCommissioning — the only way a
// commissioned node without one got its network.
func (e *Endpoint) Conformance() ConformanceReport {
	tree, ok := e.conformanceTree()
	if !ok {
		return ConformanceReport{Status: ConformanceUnknown}
	}
	self := tree.subjects[e.number]
	if !self.modelled() {
		return ConformanceReport{Status: ConformanceUnknown}
	}
	report := ConformanceReport{Unjudged: self.unjudged()}
	found := tree.tree.Check(e.number)
	for i := range found {
		if strings.HasPrefix(found[i].Requirement, "client:") {
			report.Clients = append(report.Clients, found[i])
			continue
		}
		report.Violations = append(report.Violations, found[i])
	}
	switch {
	case len(report.Violations) > 0:
		report.Status = ConformanceViolated
	case len(report.Unjudged) > 0:
		report.Status = ConformanceIncomplete
	default:
		report.Status = ConformanceClean
	}
	return report
}

// imageTree is the image as the validator reads it.
type imageTree struct {
	tree     endpoint.DeviceTypeTree
	subjects map[datatype.EndpointNumber]*imageSubject
}

// conformanceTree snapshots the installed tree e is on, under the image's
// lock; ok false when e is not installed or its Descriptor has not
// delivered its DeviceTypeList and ServerList.
func (e *Endpoint) conformanceTree() (imageTree, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.installed || e.destroyed {
		return imageTree{}, false
	}
	root := e
	for root.owner != nil {
		root = root.owner
	}
	t := imageTree{tree: endpoint.DeviceTypeTree{Version: e.version}, subjects: map[datatype.EndpointNumber]*imageSubject{}}
	var visit func(ep *Endpoint)
	visit = func(ep *Endpoint) {
		if _, seen := t.subjects[ep.number]; seen {
			return
		}
		s := snapshotSubject(ep)
		t.subjects[ep.number] = s
		t.tree.Endpoints = append(t.tree.Endpoints, s)
		for _, part := range ep.partsLocked() {
			visit(part)
		}
	}
	visit(root)
	if self := t.subjects[e.number]; self == nil || !self.described {
		return imageTree{}, false
	}
	custom := !slices.Contains(t.subjects[root.number].servers, networkCommissioningClusterID)
	t.tree.NodeConditions = func(datatype.EndpointNumber) []string {
		if custom {
			return []string{"CustomNetworkConfig"}
		}
		return nil
	}
	return t, true
}

// imageSubject is one endpoint of the image as the validator reads it, a
// copy taken under the image's lock.
type imageSubject struct {
	version   *schema.VersionProfile
	number    datatype.EndpointNumber
	described bool
	types     []datatype.DeviceTypeID
	servers   []datatype.ClusterID
	clients   []datatype.ClusterID
	parts     []datatype.EndpointNumber
	shapes    map[datatype.ClusterID]endpoint.ClusterShape
}

// snapshotSubject copies ep's Descriptor lists and its clusters' shapes;
// the caller holds the lock.
func snapshotSubject(ep *Endpoint) *imageSubject {
	s := &imageSubject{version: ep.version, number: ep.number, shapes: map[datatype.ClusterID]endpoint.ClusterShape{}}
	for _, part := range ep.partsLocked() {
		s.parts = append(s.parts, part.number)
	}
	if d := ep.clusters[descriptor.ClusterID]; d != nil {
		values := d.cache.values
		dtl, hasTypes := values[descriptor.AttrDeviceTypeList]
		sl, hasServers := values[descriptor.AttrServerList]
		s.described = hasTypes && isList(dtl) && hasServers && isList(sl)
		if s.described {
			for _, dt := range deviceTypeEntries(dtl) {
				s.types = append(s.types, dt.DeviceType)
			}
			s.servers = rawIDList[datatype.ClusterID](sl)
		}
		if cl, ok := values[descriptor.AttrClientList]; ok {
			s.clients = rawIDList[datatype.ClusterID](cl)
		}
	}
	for _, id := range s.servers {
		c := ep.clusters[id]
		if c == nil || c.injected == nil {
			continue
		}
		sh := endpoint.ClusterShape{
			FeatureMap: c.injected.featureMap, FeaturesKnown: c.in.hasFeatures,
			Attributes: slices.Clone(c.injected.attributes), AttributesKnown: c.injected.attributeListReported,
			AcceptedCommands: slices.Clone(c.injected.accepted),
		}
		if v, ok := c.cache.values[spec.AttrAcceptedCommandList]; ok && isList(v) {
			sh.CommandsKnown = true
		}
		if v, ok := c.cache.values[spec.AttrEventList]; ok && isList(v) {
			sh.Events, sh.EventsKnown = idList[datatype.EventID](v), true
		}
		s.shapes[id] = sh
	}
	return s
}

// rawIDList is a list node's numeric entries in the peer's order, without
// duplicates.
func rawIDList[T ~uint32](n spec.Node) []T {
	if !isList(n) {
		return nil
	}
	// A set, not a search of out: the list is the peer's, as long as the
	// image quota admits, and this runs under the image's read lock that
	// report application waits for.
	out := make([]T, 0, len(n.Children))
	seen := make(map[T]struct{}, len(n.Children))
	for _, e := range n.Children {
		if !isUint(e) || e.El.Uint > 0xFFFF_FFFF {
			continue
		}
		id := T(e.El.Uint)
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

// modelled reports whether a device type the endpoint lists is in the
// model — what the validator can judge it by.
func (s *imageSubject) modelled() bool {
	return slices.ContainsFunc(s.types, func(devtype datatype.DeviceTypeID) bool {
		_, ok := s.version.DeviceTypeDefinitionOf(devtype)
		return ok
	})
}

// unjudged are the listed server clusters whose inside is not judged: no
// shape, or no FeatureMap, AttributeList or AcceptedCommandList yet.
func (s *imageSubject) unjudged() []datatype.ClusterID {
	var out []datatype.ClusterID
	for _, id := range s.servers {
		sh, ok := s.shapes[id]
		if !ok || !sh.FeaturesKnown || !sh.AttributesKnown || !sh.CommandsKnown {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (s *imageSubject) EndpointNumber() datatype.EndpointNumber { return s.number }
func (s *imageSubject) DeviceTypeIDs() []datatype.DeviceTypeID  { return s.types }
func (s *imageSubject) ServerClusterIDs() []datatype.ClusterID  { return s.servers }
func (s *imageSubject) ClientClusterIDs() []datatype.ClusterID  { return s.clients }
func (s *imageSubject) StatedConditions() []string              { return nil }
func (s *imageSubject) PartNumbers() []datatype.EndpointNumber  { return s.parts }

func (s *imageSubject) ServerClusterShape(cluster datatype.ClusterID) (endpoint.ClusterShape, bool) {
	sh, ok := s.shapes[cluster]
	return sh, ok
}
