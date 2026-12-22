// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/specserver"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// ViolationKind is the kind of a device type violation: matter.js's
// DeviceTypeViolation.Kind verbatim. This file ports parts of matter.js
// packages/model/src/logic/device-types/DeviceTypeViolation.ts.
type ViolationKind string

// Violation kinds.
const (
	// ViolationMissing: a mandatory cluster or element is absent.
	ViolationMissing ViolationKind = "missing"
	// ViolationDisallowed: a cluster, element or component device type is
	// present that its conformance forbids whatever conditions hold (an X,
	// a D or its feature terms; a false condition never disallows).
	ViolationDisallowed ViolationKind = "disallowed"
	// ViolationInstanceCount: a component requirement, a choice of them or
	// a Descendant condition matches too few or too many endpoints, or an
	// instance of a component requirement is filled by none.
	ViolationInstanceCount ViolationKind = "instanceCount"
	// ViolationSingletonMisplaced: a server cluster a device type in the
	// node scope declares a singleton is on an endpoint that neither
	// declares it nor lists it.
	ViolationSingletonMisplaced ViolationKind = "singletonMisplaced"
	// ViolationUnknownCondition: a condition the host states for the
	// endpoint names no condition in its scope.
	ViolationUnknownCondition ViolationKind = "unknownCondition"
	// ViolationUnimplemented: a command the conformance of a server
	// cluster requires is the server's unimplemented stub — matter.js's
	// "Throws unimplemented exception" of #validateRequiredCommands
	// (ValidatedElements.ts:357-372 at effbe2151), which matter.js logs, and
	// under strict validation refuses, when it constructs the behavior,
	// not as a device-type violation. Its DeviceType names the cluster,
	// its Requirement "<cluster>.<command>".
	ViolationUnimplemented ViolationKind = "unimplemented"
)

// DeviceTypeViolation is one departure of an endpoint from a requirement of
// a device type it lists (or of the Base device type). The first five
// fields are matter.js's DeviceTypeViolation; the rest locate the
// requirement for a host that acts on it.
type DeviceTypeViolation struct {
	// Endpoint is the endpoint that departs.
	Endpoint datatype.EndpointNumber
	// DeviceType names the device type whose requirement is violated: one
	// the endpoint lists, "Base", the device type declaring a misplaced
	// singleton, the composing device type of a component, or the
	// asserting device type of a Descendant condition count.
	DeviceType string
	// DeviceTypeID is that device type's id; zero for Base and where the
	// violation names none.
	DeviceTypeID datatype.DeviceTypeID
	// Requirement is matter.js's requirement path: "Identify", "OnOff.LT",
	// "client:OnOff", "Identify.TriggerEffect", "device:PowerSource",
	// "device:ElectricalSensor#2", "condition:Cooler", or the stated
	// condition name of an unknown condition.
	Requirement string
	Kind        ViolationKind
	// Detail describes the departure for a developer, as matter.js words it.
	Detail string

	// Cluster is the cluster the requirement concerns, where it concerns
	// one (HasCluster).
	Cluster    datatype.ClusterID
	HasCluster bool
	// Element is the kind of an element requirement (feature, attribute,
	// command, event); empty for a cluster, component or condition
	// requirement. ElementName is the feature code or element name,
	// ElementID the attribute, command or event id.
	Element     schema.RequirementElement
	ElementName string
	ElementID   uint32
	// Conformance is the requirement's conformance as matter.js prints it;
	// empty when it states none.
	Conformance string
	// Conditions are the names in that conformance that held for the
	// endpoint — the conditions (and features) that made it apply.
	Conditions []string
	// AssertedAtRoot marks a violation of the node endpoint that goes
	// away once the conditions only a device type of the node scope
	// asserts at the Root location are false — Camera's
	// TimeSyncWithNtpcCond for the Root Node. [DeviceTypeValidator] never
	// refuses it and reports it apart ([DeviceTypeVerdict].FreshAssertedAtRoot).
	// Mirrors matter.js DeviceTypeViolation.assertedAtRoot
	// (packages/model/src/logic/device-types/DeviceTypeViolation.ts:53-59
	// at effbe2151).
	AssertedAtRoot bool
}

// Key identifies the violation on its endpoint: its kind and requirement
// path (matter.js DeviceTypeViolation.keyOf). Two violations with one key
// report one departure.
func (v DeviceTypeViolation) Key() string { return string(v.Kind) + " " + v.Requirement }

// String renders the violation as matter.js logs it, prefixed with the
// endpoint.
func (v DeviceTypeViolation) String() string {
	return fmt.Sprintf("endpoint %d: %s %s %s: %s", v.Endpoint, v.Kind, v.DeviceType, v.Requirement, v.Detail)
}

// ValidateDeviceTypes judges every endpoint of t against the device types
// it lists in its Descriptor DeviceTypeList, and the Base device type, in
// one pass — matter.js's DeviceTypeConformanceService.validateNodeScope
// over DeviceTypeConformance.check (packages/node/src/node/server/
// DeviceTypeConformanceService.ts, packages/model/src/logic/device-types/
// DeviceTypeConformance.ts). It returns every violation, endpoint by
// endpoint in topology order, each endpoint's in the order matter.js finds
// them. It neither logs nor refuses; [DeviceTypeValidator] adds what
// matter.js's service does with a verdict.
//
// What the endpoint offers is read as a controller reads it: the server
// clusters [ClusterServers] mounts (the root's and the Aggregator's as
// published), each one's FeatureMap, AttributeList and AcceptedCommandList
// (synthesised as the dispatcher synthesises them), its event list, and
// the Descriptor's DeviceTypeList and ClientList.
//
// Conditions are decided as matter.js decides them: structurally from the
// tree (Node, App, Simple, Dynamic, Composed, Client, Server, Duplicate),
// from condition requirements the device types assert (Root, Self,
// Descendant), from the node's configuration — CustomNetworkConfig unless
// the node commissions over BLE ([Topology].CommissionsOverBLE), and
// Ethernet / WiFi /
// Thread from the features of a NetworkCommissioning server in the node
// scope — and from [Endpoint.DeviceConditions], what the host states. Every
// other condition is not true, and a condition that is not true never
// makes a requirement disallowed: what only a condition could require is
// left unjudged, as the certification harness leaves it.
func ValidateDeviceTypes(t *Topology) []DeviceTypeViolation {
	if t == nil {
		return nil
	}
	return topologyTree(t).Validate()
}

// topologyTree adapts an assembled topology to the validator's input: one
// [DeviceTypeSubject] per endpoint, in topology order, and the node's
// conditions.
func topologyTree(t *Topology) DeviceTypeTree {
	byID := map[datatype.EndpointNumber]*Endpoint{}
	for _, ep := range t.Endpoints {
		if ep != nil {
			byID[ep.ID] = ep
		}
	}
	subjects := make([]*assembledSubject, 0, len(t.Endpoints))
	byNumber := map[datatype.EndpointNumber]*assembledSubject{}
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		s := &assembledSubject{ep: ep, servers: ClusterServers(ep)}
		for _, srv := range s.servers {
			if d, ok := srv.(*mattercore.Descriptor); ok {
				s.descriptor = d
			}
		}
		subjects = append(subjects, s)
		if _, dup := byNumber[ep.ID]; !dup {
			byNumber[ep.ID] = s
		}
	}
	for _, s := range subjects {
		if parent, ok := assembledParentOf(byID, s.ep); ok {
			byNumber[parent].parts = append(byNumber[parent].parts, s.ep.ID)
		}
	}
	tree := DeviceTypeTree{Endpoints: make([]DeviceTypeSubject, 0, len(subjects)), NodeConditions: assembledNodeConditions(t.CommissionsOverBLE)}
	for _, s := range subjects {
		tree.Endpoints = append(tree.Endpoints, s)
	}
	return tree
}

// assembledParentOf: a bridged endpoint's ParentEndpointID; the root for
// every other endpoint but the root itself, which owns the tree.
func assembledParentOf(byID map[datatype.EndpointNumber]*Endpoint, e *Endpoint) (datatype.EndpointNumber, bool) {
	if e == nil || e.IsRoot() {
		return 0, false
	}
	parent := datatype.EndpointNumber(0)
	if e.HasParentEndpointID {
		parent = e.ParentEndpointID
	}
	if _, ok := byID[parent]; !ok || parent == e.ID {
		return 0, false
	}
	return parent, true
}

// newTopologyFacts is the facts the validation pass reads of an assembled
// topology.
func newTopologyFacts(t *Topology) *subjectFacts { return newSubjectFacts(topologyTree(t)) }

// assembledSubject is an assembled endpoint as the validator reads it — as
// a controller reads it: the server clusters [ClusterServers] mounts, each
// one's FeatureMap, AttributeList and AcceptedCommandList (synthesised as
// the dispatcher synthesises them) and its event list, and the
// Descriptor's DeviceTypeList and ClientList.
type assembledSubject struct {
	ep         *Endpoint
	servers    []contract.ClusterServer
	descriptor *mattercore.Descriptor
	parts      []datatype.EndpointNumber
}

func (s *assembledSubject) EndpointNumber() datatype.EndpointNumber { return s.ep.ID }

// DeviceTypeIDs: the Descriptor's DeviceTypeList, as a controller reads
// it; the endpoint's DeviceType when it serves no Descriptor.
func (s *assembledSubject) DeviceTypeIDs() []datatype.DeviceTypeID {
	if d := s.descriptor; d != nil {
		if v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); ok {
			if list, ok := v.([]descdef.DeviceTypeStruct); ok {
				ids := make([]datatype.DeviceTypeID, 0, len(list))
				for _, dt := range list {
					ids = append(ids, dt.DeviceType)
				}
				return ids
			}
		}
	}
	if s.ep.DeviceType != 0 {
		return []datatype.DeviceTypeID{s.ep.DeviceType}
	}
	return nil
}

func (s *assembledSubject) ServerClusterIDs() []datatype.ClusterID {
	var ids []datatype.ClusterID
	for _, srv := range s.servers {
		if srv != nil && !slices.Contains(ids, srv.MatterDescribe().ID) {
			ids = append(ids, srv.MatterDescribe().ID)
		}
	}
	return ids
}

// ClientClusterIDs: the Descriptor's ClientList.
func (s *assembledSubject) ClientClusterIDs() []datatype.ClusterID {
	if d := s.descriptor; d != nil {
		if v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002); ok {
			if list, ok := v.([]datatype.ClusterID); ok {
				return list
			}
		}
	}
	return nil
}

func (s *assembledSubject) server(clusterID datatype.ClusterID) contract.ClusterServer {
	for _, srv := range s.servers {
		if srv != nil && srv.MatterDescribe().ID == clusterID {
			return srv
		}
	}
	return nil
}

// ServerClusterShape reads the server as a controller reads it; an
// assembled server's shape is always known.
func (s *assembledSubject) ServerClusterShape(clusterID datatype.ClusterID) (ClusterShape, bool) {
	srv := s.server(clusterID)
	if srv == nil {
		return ClusterShape{}, false
	}
	sh := ClusterShape{
		FeaturesKnown: true, AttributesKnown: true, CommandsKnown: true, EventsKnown: true,
		Attributes:       typedIDs[datatype.AttributeID](GlobalList(srv, spec.AttrAttributeList)),
		AcceptedCommands: typedIDs[datatype.CommandID](GlobalList(srv, spec.AttrAcceptedCommandList)),
	}
	sh.FeatureMap = featureMapOf(srv)
	sh.Events = srv.MatterDescribe().Events
	if u, ok := srv.(specserver.CommandImplementationReporter); ok {
		sh.UnimplementedCommands = u.UnimplementedMandatoryCommands()
	}
	return sh, true
}

func (s *assembledSubject) StatedConditions() []string { return s.ep.DeviceConditions }

func (s *assembledSubject) PartNumbers() []datatype.EndpointNumber { return s.parts }

// featureMapOf reads the server's FeatureMap; 0 when it answers none or a
// value that is not one.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func featureMapOf(srv contract.ClusterServer) uint32 {
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		return 0
	}
	return uintOf(v)
}

// assembledNodeConditions: CustomNetworkConfig for a node that does not
// commission over BLE, none for one that does — matter.js
// ServerEndpointFacts.nodeConditionsOf (ServerEndpointFacts.ts:131-145 at
// effbe2151): "a node that does not commission over BLE only supports
// out-of-band-configured networking".
func assembledNodeConditions(overBLE bool) func(datatype.EndpointNumber) []string {
	if overBLE {
		return func(datatype.EndpointNumber) []string { return nil }
	}
	return func(datatype.EndpointNumber) []string { return []string{condCustomNetworkConfig} }
}

// DeviceTypeValidationMode selects what [DeviceTypeValidator] does with a
// violation: matter.js's `endpoint.validation` modes.
type DeviceTypeValidationMode int

// Validation modes.
const (
	// DeviceTypeValidationWarn, the default: a new violation is reported
	// for logging; only a misplaced singleton is refused.
	DeviceTypeValidationWarn DeviceTypeValidationMode = iota
	// DeviceTypeValidationStrict: a new violation is refused where an
	// addition may have caused it (the added endpoint and its subtree, its
	// ancestors and its siblings), as matter.js refuses only at
	// construction; any other new violation is reported — for tests and
	// for a host that must not run a non-conforming topology.
	DeviceTypeValidationStrict
	// DeviceTypeValidationOff: nothing is judged or recorded but singleton
	// placement, which is still refused.
	DeviceTypeValidationOff
)

// String names the mode as matter.js spells it.
func (m DeviceTypeValidationMode) String() string {
	switch m {
	case DeviceTypeValidationStrict:
		return "strict"
	case DeviceTypeValidationOff:
		return "off"
	default:
		return "warn"
	}
}

// DeviceTypeConformanceError refuses a topology: matter.js's
// DeviceTypeConformanceError, carrying the new violations of every refused
// endpoint, the first refused first.
type DeviceTypeConformanceError struct {
	Violations []DeviceTypeViolation
}

// Error names the refused endpoints and the violations.
func (e *DeviceTypeConformanceError) Error() string {
	var eps []string
	parts := make([]string, 0, len(e.Violations))
	for i := range e.Violations {
		v := &e.Violations[i]
		if ep := strconv.FormatUint(uint64(v.Endpoint), 10); !slices.Contains(eps, ep) {
			eps = append(eps, ep)
		}
		parts = append(parts, v.String())
	}
	return fmt.Sprintf("endpoint: device type conformance refuses endpoint(s) %s: %s",
		strings.Join(eps, ", "), strings.Join(parts, "; "))
}

// DeviceTypeVerdict is one validation by a [DeviceTypeValidator].
type DeviceTypeVerdict struct {
	// Violations are every current violation, by endpoint in topology
	// order.
	Violations []DeviceTypeViolation
	// Fresh are those not reported by an earlier validation — what
	// matter.js logs, once, as a warning. A violation reported before only
	// as AssertedAtRoot is fresh once it binds.
	Fresh []DeviceTypeViolation
	// FreshAssertedAtRoot are the fresh violations flagged AssertedAtRoot,
	// apart from Fresh: what matter.js logs at debug level as "does not
	// meet requirements that device types of its node assert at the Root"
	// and never refuses (DeviceTypeConformanceService.ts:401, :433-442 at
	// effbe2151).
	FreshAssertedAtRoot []DeviceTypeViolation
}

// DeviceTypeValidator holds a node's topologies to their device types
// across reassemblies, as matter.js's DeviceTypeConformanceService holds a
// server node's endpoints: each violation is reported once while it
// persists, and is reported again after it went away and came back. Safe
// for concurrent use.
type DeviceTypeValidator struct {
	// mu guards known, recorded and reported.
	mu   sync.Mutex
	mode DeviceTypeValidationMode
	// reported are the violations reported, by endpoint and key; the
	// value is whether the report was flagged AssertedAtRoot.
	reported map[datatype.EndpointNumber]map[string]bool
	recorded []DeviceTypeViolation
	// known are the endpoints of the last recorded validation; one not
	// among them is an addition. Nil before the first.
	known map[datatype.EndpointNumber]bool
}

// NewDeviceTypeValidator returns a validator in mode.
func NewDeviceTypeValidator(mode DeviceTypeValidationMode) *DeviceTypeValidator {
	return &DeviceTypeValidator{mode: mode, reported: map[datatype.EndpointNumber]map[string]bool{}}
}

// Mode returns the validator's mode.
func (v *DeviceTypeValidator) Mode() DeviceTypeValidationMode { return v.mode }

// Validate judges t (see [ValidateDeviceTypes]), and reports each mandatory
// command a server leaves unimplemented ([ViolationUnimplemented]) with the
// endpoint's violations. A topology is a set of
// changes to the one validated before: endpoints it adds (an endpoint
// number the last recorded validation did not hold — every endpoint, the
// first time), and endpoints it changes or removes. An endpoint with a new
// misplaced singleton is refused in every mode (ADR 0016) — the first in
// tree order alone, with its misplaced singletons, as matter.js's
// #assertPlacement refuses before anything else is judged. Strict refuses
// any other new violation only where an addition may have caused it, as
// matter.js refuses only at construction:
//
//   - the endpoints an addition may cause a violation on are the added
//     endpoint and its descendants, its ancestors and its siblings
//     (matter.js #affectedBy for an "added" change: the subtree, the
//     ancestors, the siblings whose Duplicate condition flips);
//   - a new violation anywhere else — one a change of an endpoint already
//     installed caused, a changed device type list or server set, a
//     removed part — is reported and refuses nothing, as matter.js logs
//     rather than refuses a violation after construction.
//
// A violation flagged [DeviceTypeViolation].AssertedAtRoot is never
// refused and is reported apart, in FreshAssertedAtRoot; once it binds it
// is fresh again (DeviceTypeConformanceService.ts:401, :433-442, :479-494
// at effbe2151).
//
// A refusal returns a *DeviceTypeConformanceError with the refused
// endpoints' new violations and records nothing, so the next validation
// judges them again. Otherwise the verdict is recorded and returned; its
// Fresh violations are the ones to log. In mode off only singleton
// placement is judged and nothing is recorded; a mandatory command left
// unimplemented is still reported, once.
//
// Mirrors packages/node/src/node/server/DeviceTypeConformanceService.ts at
// effbe2151: #validate (:384-454, refusal only where refuse holds, atomic for
// a construction pass), constructed (:159-173, an addition judged with
// refusal over #affectedBy :525-619), the runtime triggers judged with
// `{ refuse: false }` (:295, :335-338). matter.js logs a singleton a
// runtime change misplaces; the module refuses it in every mode
// (ADR 0016).
func (v *DeviceTypeValidator) Validate(t *Topology) (DeviceTypeVerdict, error) {
	return v.judge(withUnimplemented(t, ValidateDeviceTypes(t)), shapeOfTopology(t))
}

// treeShape is what [DeviceTypeValidator] reads of a tree beside its
// violations: the endpoints in tree order and each one's parent.
type treeShape struct {
	order  []datatype.EndpointNumber
	parent map[datatype.EndpointNumber]datatype.EndpointNumber
}

// shapeOfTopology is t's shape: the parent [assembledParentOf] names.
func shapeOfTopology(t *Topology) treeShape {
	sh := treeShape{parent: map[datatype.EndpointNumber]datatype.EndpointNumber{}}
	if t == nil {
		return sh
	}
	byID := map[datatype.EndpointNumber]*Endpoint{}
	for _, ep := range t.Endpoints {
		if ep != nil {
			byID[ep.ID] = ep
		}
	}
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		sh.order = append(sh.order, ep.ID)
		if p, ok := assembledParentOf(byID, ep); ok {
			sh.parent[ep.ID] = p
		}
	}
	return sh
}

// judge is [DeviceTypeValidator.Validate] over a tree's violations and
// shape.
func (v *DeviceTypeValidator) judge(all []DeviceTypeViolation, shape treeShape) (DeviceTypeVerdict, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.mode == DeviceTypeValidationOff {
		if first := firstMisplacing(all, nil); len(first) > 0 {
			return DeviceTypeVerdict{}, &DeviceTypeConformanceError{Violations: first}
		}
		// A mandatory command left unimplemented is reported whatever the
		// mode: matter.js warns of it when it constructs the behavior,
		// which the device-type validation mode does not switch off
		// (ValidatedElements.ts:154-180 report, :357-372 at effbe2151).
		var verdict DeviceTypeVerdict
		reported := map[datatype.EndpointNumber]map[string]bool{}
		for i := range all {
			if viol := &all[i]; viol.Kind == ViolationUnimplemented {
				if reported[viol.Endpoint] == nil {
					reported[viol.Endpoint] = map[string]bool{}
				}
				reported[viol.Endpoint][viol.Key()] = false
				if _, ok := v.reported[viol.Endpoint][viol.Key()]; !ok {
					verdict.Fresh = append(verdict.Fresh, *viol)
				}
			}
		}
		v.reported = reported
		return verdict, nil
	}
	affected := v.affectedByAdditions(shape)
	verdict := DeviceTypeVerdict{Violations: all}
	byEndpoint := map[datatype.EndpointNumber]map[string]bool{}
	refused := map[datatype.EndpointNumber]bool{}
	for i := range all {
		viol := &all[i]
		if byEndpoint[viol.Endpoint] == nil {
			byEndpoint[viol.Endpoint] = map[string]bool{}
		}
		byEndpoint[viol.Endpoint][viol.Key()] = viol.AssertedAtRoot
		// A violation that loses its Root-assertion flag now binds, so it
		// is reported again (#judge, DeviceTypeConformanceService.ts:479-494
		// at effbe2151).
		if flagged, ok := v.reported[viol.Endpoint][viol.Key()]; ok && (!flagged || viol.AssertedAtRoot) {
			continue
		}
		if viol.AssertedAtRoot {
			verdict.FreshAssertedAtRoot = append(verdict.FreshAssertedAtRoot, *viol)
			continue
		}
		verdict.Fresh = append(verdict.Fresh, *viol)
		if viol.Kind == ViolationSingletonMisplaced || (v.mode == DeviceTypeValidationStrict && affected[viol.Endpoint]) {
			refused[viol.Endpoint] = true
		}
	}
	if len(refused) > 0 {
		if first := firstMisplacing(verdict.Fresh, refused); len(first) > 0 {
			return DeviceTypeVerdict{}, &DeviceTypeConformanceError{Violations: first}
		}
		var fresh []DeviceTypeViolation
		for i := range verdict.Fresh {
			if refused[verdict.Fresh[i].Endpoint] {
				fresh = append(fresh, verdict.Fresh[i])
			}
		}
		return DeviceTypeVerdict{}, &DeviceTypeConformanceError{Violations: fresh}
	}
	v.reported = byEndpoint
	v.recorded = all
	v.known = map[datatype.EndpointNumber]bool{}
	for _, id := range shape.order {
		v.known[id] = true
	}
	return verdict, nil
}

// firstMisplacing returns the misplaced-singleton violations of the first
// endpoint in tree order that has one (of those within names, when within
// is not nil): matter.js refuses that endpoint alone, before the behaviors
// initialize and before the pass judges anything else
// (DeviceTypeConformanceService.ts:371-382 #assertPlacement at effbe2151,
// DeviceTypeConformance.misplacedSingletons' first entry).
func firstMisplacing(vs []DeviceTypeViolation, within map[datatype.EndpointNumber]bool) []DeviceTypeViolation {
	var out []DeviceTypeViolation
	for i := range vs {
		viol := &vs[i]
		if viol.Kind != ViolationSingletonMisplaced || (within != nil && !within[viol.Endpoint]) {
			continue
		}
		if len(out) > 0 && out[0].Endpoint != viol.Endpoint {
			continue
		}
		out = append(out, *viol)
	}
	return out
}

// affectedByAdditions returns the endpoints of the tree an addition may
// cause a violation on: each endpoint the last recorded validation did not
// hold, its descendants, its ancestors and its siblings.
func (v *DeviceTypeValidator) affectedByAdditions(shape treeShape) map[datatype.EndpointNumber]bool {
	added, affected := map[datatype.EndpointNumber]bool{}, map[datatype.EndpointNumber]bool{}
	children := map[datatype.EndpointNumber][]datatype.EndpointNumber{}
	for _, id := range shape.order {
		if p, ok := shape.parent[id]; ok {
			children[p] = append(children[p], id)
		}
	}
	var subtree func(id datatype.EndpointNumber)
	subtree = func(id datatype.EndpointNumber) {
		if added[id] {
			return
		}
		added[id], affected[id] = true, true
		for _, c := range children[id] {
			subtree(c)
		}
	}
	for _, id := range shape.order {
		if !v.known[id] {
			subtree(id)
		}
	}
	for id := range added {
		p, ok := shape.parent[id]
		if !ok {
			continue
		}
		for _, sibling := range children[p] {
			affected[sibling] = true
		}
		for seen := map[datatype.EndpointNumber]bool{}; ok && !seen[p]; p, ok = shape.parent[p] {
			seen[p] = true
			affected[p] = true
		}
	}
	return affected
}

// withUnimplemented adds to an endpoint's device-type violations the
// [ViolationUnimplemented] of its servers, after its own, keeping the
// topology order.
func withUnimplemented(t *Topology, all []DeviceTypeViolation) []DeviceTypeViolation {
	if t == nil {
		return all
	}
	tree := topologyTree(t)
	out := make([]DeviceTypeViolation, 0, len(all))
	i := 0
	for _, s := range tree.Endpoints {
		ep := s.EndpointNumber()
		for i < len(all) && all[i].Endpoint == ep {
			out = append(out, all[i])
			i++
		}
		out = append(out, unimplementedOf(s)...)
	}
	return append(out, all[i:]...)
}

// Violations returns what the last recorded validation found (matter.js
// violationsOf, for every endpoint at once). Empty in mode off.
func (v *DeviceTypeValidator) Violations() []DeviceTypeViolation {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]DeviceTypeViolation(nil), v.recorded...)
}
