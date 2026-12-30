// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// DeviceTypeSubject is one endpoint as device type validation reads it:
// matter.js's DeviceTypeFacts asked of one endpoint
// (packages/model/src/logic/device-types/DeviceTypeFacts.ts:16-69). It is
// the validator's one input: an assembled endpoint answers it (the
// topology's adapter, [ValidateDeviceTypes]) and so does a controller's
// image of a remote endpoint (controller/client's Endpoint.Conformance), so
// both are judged by the one implementation.
//
// matter.js answers the facts for a server node only
// (packages/node/src/node/server/ServerEndpointFacts.ts:25); a client
// view's subject is this module's extension, and what it cannot know yet
// it reports as unknown ([ClusterShape]) instead of absent.
type DeviceTypeSubject interface {
	// EndpointNumber is the endpoint number.
	EndpointNumber() datatype.EndpointNumber
	// DeviceTypeIDs are the device types the endpoint lists (its
	// Descriptor's DeviceTypeList), the ones the model does not define
	// included (DeviceTypeFacts.ts:33-36).
	DeviceTypeIDs() []datatype.DeviceTypeID
	// ServerClusterIDs are the endpoint's server clusters (its ServerList).
	ServerClusterIDs() []datatype.ClusterID
	// ClientClusterIDs are the endpoint's client clusters (its ClientList).
	ClientClusterIDs() []datatype.ClusterID
	// ServerClusterShape is what the endpoint's server cluster reports of
	// itself; ok false while its shape is not known, and then nothing
	// nested in a requirement of the cluster is judged.
	ServerClusterShape(cluster datatype.ClusterID) (shape ClusterShape, ok bool)
	// StatedConditions are the condition names stated for the endpoint, as
	// spelled (DeviceTypeFacts.ts:54-57).
	StatedConditions() []string
	// PartNumbers are the endpoint's direct children (DeviceTypeFacts.ts:
	// 22-25); a number the tree does not hold is ignored.
	PartNumbers() []datatype.EndpointNumber
}

// ClusterShape is what one server cluster reports of itself: its
// FeatureMap and the ids of its AttributeList, AcceptedCommandList and
// event list — matter.js's DeviceTypeFacts.Elements with the features
// (DeviceTypeFacts.ts:38-52, :71-80). A list the subject cannot know yet
// (a remote cluster whose list has not arrived) is not Known, and the
// requirements of its kind are not judged; an unknown FeatureMap leaves
// every requirement nested in the cluster unjudged, since the features
// decide what the others require.
type ClusterShape struct {
	FeatureMap    uint32
	FeaturesKnown bool

	Attributes      []datatype.AttributeID
	AttributesKnown bool

	AcceptedCommands []datatype.CommandID
	CommandsKnown    bool

	Events      []datatype.EventID
	EventsKnown bool

	// UnimplementedCommands are the request commands the cluster's
	// conformance requires that its server leaves unimplemented
	// (specserver.Server.UnimplementedMandatoryCommands, matter.js
	// Behavior.unimplemented): each is a [ViolationUnimplemented].
	UnimplementedCommands []datatype.CommandID
}

// DeviceTypeTree is a tree of endpoints to judge: every endpoint of a node
// (or of several), its node endpoints at the roots, ordered as the
// violations are to come back.
type DeviceTypeTree struct {
	// Version is the profile of the Matter version whose device types and
	// clusters the tree is judged by; required.
	Version *schema.VersionProfile
	// Endpoints are the tree's endpoints; a nil entry is skipped.
	Endpoints []DeviceTypeSubject
	// NodeConditions adds what the tree does not show, the node's
	// configuration (DeviceTypeFacts.ts:59-63). It may be nil.
	NodeConditions func(nodeEndpoint datatype.EndpointNumber) []string
}

// Validate judges every endpoint of the tree against the device types it
// lists and the Base device type — [ValidateDeviceTypes] for any subjects.
// The violations come back endpoint by endpoint in tree order.
func (tree DeviceTypeTree) Validate() []DeviceTypeViolation {
	facts := newSubjectFacts(tree)
	pass := newDTPass(facts, deviceTypeLookups(tree.Version))
	var out []DeviceTypeViolation
	for _, s := range tree.Endpoints {
		if s != nil {
			out = append(out, pass.judged(s.EndpointNumber())...)
		}
	}
	return out
}

// unimplementedOf is a [ViolationUnimplemented] for every mandatory
// command a server cluster of s leaves unimplemented, cluster by cluster
// in ServerList order — not a device-type violation, so
// [ValidateDeviceTypes] leaves it out and [DeviceTypeValidator] adds it:
// matter.js's #validateRequiredCommands
// (packages/node/src/behavior/cluster/ValidatedElements.ts:357-372 at
// 2fc8945be), which warns "Throws unimplemented exception" and, under
// strict validation, refuses the behavior (ClusterImplementationError,
// :26-37; strict set at ServerBehaviorBacking.ts:104-106).
func unimplementedOf(defs *spec.Definitions, s DeviceTypeSubject) []DeviceTypeViolation {
	var out []DeviceTypeViolation
	for _, cluster := range s.ServerClusterIDs() {
		shape, ok := s.ServerClusterShape(cluster)
		if !ok || len(shape.UnimplementedCommands) == 0 {
			continue
		}
		clusterName, cmdName := fmt.Sprintf("0x%04X", cluster), func(id datatype.CommandID) string { return fmt.Sprintf("0x%02X", id) }
		if def := defs.Cluster(cluster); def != nil {
			clusterName = def.Name
			cmdName = func(id datatype.CommandID) string {
				if c := def.Command(id, spec.Request); c != nil {
					return c.Name
				}
				return fmt.Sprintf("0x%02X", id)
			}
		}
		for _, id := range shape.UnimplementedCommands {
			out = append(out, DeviceTypeViolation{
				Endpoint: s.EndpointNumber(), DeviceType: clusterName,
				Requirement: clusterName + "." + cmdName(id), Kind: ViolationUnimplemented,
				Detail:  "Throws unimplemented exception",
				Cluster: cluster, HasCluster: true,
				Element: schema.RequirementCommand, ElementName: cmdName(id), ElementID: uint32(id),
			})
		}
	}
	return out
}

// Check judges one endpoint of the tree, in the context of the whole tree
// (its node scope decides its conditions); nil when the tree has no such
// endpoint.
func (tree DeviceTypeTree) Check(ep datatype.EndpointNumber) []DeviceTypeViolation {
	facts := newSubjectFacts(tree)
	if _, ok := facts.byID[ep]; !ok {
		return nil
	}
	return newDTPass(facts, deviceTypeLookups(tree.Version)).check(ep)
}

// subjectFacts answers dtFacts over a [DeviceTypeTree]: the one adapter
// between the validation pass and its inputs.
type subjectFacts struct {
	version  *schema.VersionProfile
	byID     map[datatype.EndpointNumber]DeviceTypeSubject
	parent   map[datatype.EndpointNumber]datatype.EndpointNumber
	children map[datatype.EndpointNumber][]datatype.EndpointNumber
	node     func(datatype.EndpointNumber) []string
	shapes   map[datatype.EndpointNumber]map[datatype.ClusterID]shapeAnswer
}

// shapeAnswer is a cluster's shape as the subject answered it once.
type shapeAnswer struct {
	shape ClusterShape
	ok    bool
}

func newSubjectFacts(tree DeviceTypeTree) *subjectFacts {
	f := &subjectFacts{
		version: tree.Version,
		byID:    map[datatype.EndpointNumber]DeviceTypeSubject{}, parent: map[datatype.EndpointNumber]datatype.EndpointNumber{}, children: map[datatype.EndpointNumber][]datatype.EndpointNumber{},
		node: tree.NodeConditions, shapes: map[datatype.EndpointNumber]map[datatype.ClusterID]shapeAnswer{},
	}
	// The first subject of an endpoint number is told from a later
	// duplicate by its position in the tree, never by comparing interface
	// values: a subject's dynamic type need not be comparable.
	first := map[datatype.EndpointNumber]int{}
	for i, s := range tree.Endpoints {
		if s != nil {
			if _, dup := f.byID[s.EndpointNumber()]; !dup {
				f.byID[s.EndpointNumber()] = s
				first[s.EndpointNumber()] = i
			}
		}
	}
	for i, s := range tree.Endpoints {
		if s == nil || first[s.EndpointNumber()] != i {
			continue
		}
		ep := s.EndpointNumber()
		for _, part := range s.PartNumbers() {
			// A part the tree does not hold, the endpoint itself, and a part
			// another endpoint claimed first own nothing here.
			if _, ok := f.byID[part]; !ok || part == ep {
				continue
			}
			if _, claimed := f.parent[part]; claimed || slices.Contains(f.children[ep], part) {
				continue
			}
			// Nor does a part that is ep's ancestor: the claim would close a
			// cycle, and every walk of the tree would run round it. The parents
			// taken so far form a forest, so the walk ends.
			if f.isAncestor(part, ep) {
				continue
			}
			f.parent[part] = ep
			f.children[ep] = append(f.children[ep], part)
		}
	}
	return f
}

// isAncestor reports whether anc is ep or one of its ancestors.
func (f *subjectFacts) isAncestor(anc, ep datatype.EndpointNumber) bool {
	for cur, ok := ep, true; ok; cur, ok = f.parent[cur] {
		if cur == anc {
			return true
		}
	}
	return false
}

func (f *subjectFacts) parentOf(ep datatype.EndpointNumber) (datatype.EndpointNumber, bool) {
	p, ok := f.parent[ep]
	return p, ok
}

func (f *subjectFacts) partsOf(ep datatype.EndpointNumber) []datatype.EndpointNumber {
	return f.children[ep]
}

func (f *subjectFacts) deviceTypeIDs(ep datatype.EndpointNumber) []datatype.DeviceTypeID {
	if s := f.byID[ep]; s != nil {
		return s.DeviceTypeIDs()
	}
	return nil
}

func (f *subjectFacts) serverClusters(ep datatype.EndpointNumber) []datatype.ClusterID {
	if s := f.byID[ep]; s != nil {
		return s.ServerClusterIDs()
	}
	return nil
}

func (f *subjectFacts) clientClusters(ep datatype.EndpointNumber) []datatype.ClusterID {
	if s := f.byID[ep]; s != nil {
		return s.ClientClusterIDs()
	}
	return nil
}

// shape is the server cluster's shape, read once per pass; ok false for a
// cluster the endpoint does not serve or whose shape is unknown.
func (f *subjectFacts) shape(ep datatype.EndpointNumber, cluster datatype.ClusterID) (ClusterShape, bool) {
	s := f.byID[ep]
	if s == nil || !slices.Contains(s.ServerClusterIDs(), cluster) {
		return ClusterShape{}, false
	}
	byCluster := f.shapes[ep]
	if byCluster == nil {
		byCluster = map[datatype.ClusterID]shapeAnswer{}
		f.shapes[ep] = byCluster
	}
	a, done := byCluster[cluster]
	if !done {
		a.shape, a.ok = s.ServerClusterShape(cluster)
		byCluster[cluster] = a
	}
	return a.shape, a.ok
}

// features decodes the server's FeatureMap.
func (f *subjectFacts) features(ep datatype.EndpointNumber, cluster datatype.ClusterID) []string {
	sh, ok := f.shape(ep, cluster)
	if !ok || !sh.FeaturesKnown {
		return nil
	}
	return f.version.ClusterFeatureNames(cluster, sh.FeatureMap)
}

// supports reads the server's AttributeList, AcceptedCommandList or event
// list.
func (f *subjectFacts) supports(ep datatype.EndpointNumber, cluster datatype.ClusterID, element schema.RequirementElement, id uint32) bool {
	sh, ok := f.shape(ep, cluster)
	if !ok {
		return false
	}
	switch element {
	case schema.RequirementAttribute:
		return slices.Contains(sh.Attributes, datatype.AttributeID(id))
	case schema.RequirementCommand:
		return slices.Contains(sh.AcceptedCommands, datatype.CommandID(id))
	case schema.RequirementEvent:
		return slices.Contains(sh.Events, datatype.EventID(id))
	default:
		return false
	}
}

// judgeable reports whether a requirement of element nested in the
// endpoint's server cluster can be judged: the cluster's shape and its
// FeatureMap are known, and so is the list the element is read from.
func (f *subjectFacts) judgeable(ep datatype.EndpointNumber, cluster datatype.ClusterID, element schema.RequirementElement) bool {
	sh, ok := f.shape(ep, cluster)
	if !ok || !sh.FeaturesKnown {
		return false
	}
	switch element {
	case schema.RequirementAttribute:
		return sh.AttributesKnown
	case schema.RequirementCommand:
		return sh.CommandsKnown
	case schema.RequirementEvent:
		return sh.EventsKnown
	default:
		return true
	}
}

func (f *subjectFacts) statedConditions(ep datatype.EndpointNumber) []string {
	if s := f.byID[ep]; s != nil {
		return s.StatedConditions()
	}
	return nil
}

func (f *subjectFacts) nodeConditions(nodeEp datatype.EndpointNumber) []string {
	if f.node == nil {
		return nil
	}
	return f.node(nodeEp)
}

func (f *subjectFacts) describe(ep datatype.EndpointNumber) string {
	return fmt.Sprintf("endpoint %d", ep)
}
