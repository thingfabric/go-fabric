// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package schema

import (
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
)

// RequirementElement is what a device-type requirement requires: matter.js's
// RequirementElement.ElementType values verbatim
// (packages/model/src/elements/RequirementElement.ts).
type RequirementElement string

// Requirement elements.
const (
	RequirementServerCluster RequirementElement = "serverCluster"
	RequirementClientCluster RequirementElement = "clientCluster"
	RequirementFeature       RequirementElement = "feature"
	RequirementAttribute     RequirementElement = "attribute"
	RequirementCommand       RequirementElement = "command"
	RequirementEvent         RequirementElement = "event"
	RequirementCommandField  RequirementElement = "commandField"
	RequirementDeviceType    RequirementElement = "deviceType"
	RequirementCondition     RequirementElement = "condition"
)

// ConditionLocation is where a condition requirement asserts its condition:
// matter.js's RequirementElement.Location (Core § 9.2.6). Empty for every
// requirement that is not a condition requirement.
type ConditionLocation string

// Condition locations.
const (
	// LocationRoot asserts the condition on the node endpoint.
	LocationRoot ConditionLocation = "Root"
	// LocationSelf asserts it on the endpoint of the stating device type.
	LocationSelf ConditionLocation = "Self"
	// LocationDescendant asserts it on the endpoints of the condition's
	// declaring device type in the stating endpoint's composition.
	LocationDescendant ConditionLocation = "Descendant"
)

// Composition is how a device type composes its endpoint's PartsList:
// matter.js's EndpointComposition (DeviceTypeModel.effectiveComposition,
// Core § 9.2.7).
type Composition string

// Compositions.
const (
	// CompositionTree: the PartsList holds the endpoint's children.
	CompositionTree Composition = "tree"
	// CompositionFullFamily: the PartsList holds every descendant.
	CompositionFullFamily Composition = "full-family"
)

// DeviceClass is a device type's classification as parity/schema.json
// carries it: "simple", "utility" or "node" for a device type, "base" for
// the Base device type. "application" and "dynamic" are the two further
// values the device type validation (endpoint) and script/devicegen
// handle, which the snapshot at the pin carries for no device type.
// script/generate_matter_schema.go and
// script/devicegen state every value of the snapshot as one of these
// constants and fail on a value they do not know (#125).
type DeviceClass string

// Device classes.
const (
	DeviceClassSimple  DeviceClass = "simple"
	DeviceClassUtility DeviceClass = "utility"
	DeviceClassNode    DeviceClass = "node"
	DeviceClassBase    DeviceClass = "base"
	// DeviceClassApplication and DeviceClassDynamic: carried by no device
	// type of the snapshot at the pin (see the type).
	DeviceClassApplication DeviceClass = "application"
	DeviceClassDynamic     DeviceClass = "dynamic"
)

// ClusterClass is a cluster's effective classification as
// parity/schema.json carries it: "application", "endpoint" (an endpoint
// utility) or "node" (a node utility). The generator states every value
// of the snapshot as one of these constants and fails on a value it does
// not know (#125).
type ClusterClass string

// Cluster classes.
const (
	ClusterClassApplication ClusterClass = "application"
	ClusterClassEndpoint    ClusterClass = "endpoint"
	ClusterClassNode        ClusterClass = "node"
)

// ConformanceOp is the node type of a [Conformance]: matter.js's node type
// verbatim. The generator states every node of the snapshot as one of
// these constants and fails on a node type it does not know (#125).
type ConformanceOp string

// Conformance node types.
const (
	ConfMandatory   ConformanceOp = "M"
	ConfOptional    ConformanceOp = "O"
	ConfProvisional ConformanceOp = "P"
	ConfDeprecated  ConformanceOp = "D"
	ConfDisallowed  ConformanceOp = "X"
	ConfObsolete    ConformanceOp = "Z"
	ConfEmpty       ConformanceOp = "empty"
	ConfDesc        ConformanceOp = "desc"
	ConfName        ConformanceOp = "name"
	ConfValue       ConformanceOp = "value"
	ConfChoice      ConformanceOp = "choice"
	ConfOtherwise   ConformanceOp = "otherwise"
	ConfOptionalIf  ConformanceOp = "optionalIf"
	ConfRevision    ConformanceOp = "revision"
	ConfNot         ConformanceOp = "!"
	ConfEq          ConformanceOp = "=="
	ConfNe          ConformanceOp = "!="
	ConfOr          ConformanceOp = "|"
	ConfXor         ConformanceOp = "^"
	ConfAnd         ConformanceOp = "&"
	ConfDot         ConformanceOp = "."
	ConfGt          ConformanceOp = ">"
	ConfLt          ConformanceOp = "<"
	ConfGte         ConformanceOp = ">="
	ConfLte         ConformanceOp = "<="
)

// Condition is the name of a condition a device type declares. The
// generator states one constant per name parity/schema.json declares
// (devicetype_requirements_gen.go).
type Condition string

// Conformance is a conformance expression as matter.js parses it
// (Conformance.Ast, packages/model/src/aspects/Conformance.ts): the same
// tree cluster/spec's Conformance evaluates, kept here as a plain value so
// package schema keeps no dependency. Op is matter.js's node type ("M",
// "O", "name", "&", "otherwise", …); the zero value is "no conformance
// stated", which matter.js evaluates as optional.
type Conformance struct {
	// Text is the expression as matter.js prints it; set on the root only.
	Text string
	Op   ConformanceOp
	// Name is the referenced name of a "name" node: a condition or a
	// feature code.
	Name string
	// Value is the JSON text of a "value" node.
	Value string
	// Rev is the revision of a "revision" node ("Rev >= v4").
	Rev int
	// Choice is the parameter of a "choice" node ("O.a+").
	Choice *ConformanceChoice
	// Args are the operands, in matter.js's order: the terms of an
	// otherwise list, [lhs, rhs] of a binary operator, the operand of "!",
	// an optionalIf or a choice.
	Args []Conformance
}

// ConformanceChoice is the parameter of a choice node.
type ConformanceChoice struct {
	Name   string
	Num    int
	OrMore bool
	OrLess bool
}

// CountRange is the numeric range a requirement's constraint states —
// matter.js's RequirementModel.componentCountRange: the number of endpoints
// a component device type or a Descendant condition requirement must
// reach. Set is false when the constraint bounds no number.
type CountRange struct {
	Set    bool
	Min    int
	HasMin bool
	Max    int
	HasMax bool
}

// Contains reports whether n lies in the range (both ends inclusive).
func (r CountRange) Contains(n int) bool {
	return (!r.HasMin || n >= r.Min) && (!r.HasMax || n <= r.Max)
}

// Referent is what a requirement resolves to in matter.js's model
// (RequirementResolver): the cluster, the feature, the attribute / command /
// event, the command field, the component device type or the asserted
// condition. Resolved is false when it names nothing the model defines,
// which matter.js leaves unjudged.
type Referent struct {
	Resolved bool
	// ID is the cluster, attribute, command, event, command-field or
	// device-type id, or a feature's bit.
	ID   uint32
	Name string
	// Command names the command of a command field.
	Command string
	// Declarer names the device type declaring an asserted condition.
	Declarer string
	// Provisional marks a feature, attribute, command or event whose own
	// conformance is provisional: matter.js never reports one missing.
	Provisional bool
}

// DeviceTypeRequirement is one requirement of a device type, as matter.js's
// device type validation reads it (RequirementModel): a server or client
// cluster with its nested feature / attribute / command / event
// requirements, a component device type with the cluster requirements its
// endpoint must meet, or a condition requirement.
type DeviceTypeRequirement struct {
	Element RequirementElement
	// Name is the requirement's name as matter.js states it.
	Name string
	// ID is the cluster or device-type id; HasID is false for an element or
	// condition requirement, which names its referent by Name.
	ID    uint32
	HasID bool
	// Type is a condition requirement's qualified condition
	// ("RootNode.GroupcastListenerCond").
	Type string
	// Instance numbers a component requirement one of several of the same
	// device type; zero when it states none.
	Instance int
	// Location is where a condition requirement asserts its condition.
	Location    ConditionLocation
	Conformance Conformance
	// Constraint is the requirement's constraint as matter.js prints it;
	// Count is the range it states, where it states one.
	Constraint string
	Count      CountRange
	// Singleton is the "I" quality (Core § 7.7.3): only the declaring
	// endpoint, or one whose device types list the cluster, may carry it.
	Singleton bool
	Referent  Referent
	// Requirements are the nested requirements, in declaration order.
	Requirements []DeviceTypeRequirement
}

// DeviceTypeDefinition is one device type of the snapshot as matter.js's
// device type validation reads it (DeviceTypeModel).
type DeviceTypeDefinition struct {
	// ID is the device-type id; zero for the Base device type, which has
	// none.
	ID             datatype.DeviceTypeID
	Name           string
	Classification DeviceClass
	Revision       uint16
	Composition    Composition
	// Base names the device type this one derives from ("OnOffLight" for
	// DimmableLight); empty when it derives from none.
	Base string
	// Conditions are the conditions the device type declares itself.
	Conditions []Condition
	// Requirements are the device type's own requirements, in declaration
	// order — matter.js judges and reports them in that order.
	Requirements []DeviceTypeRequirement
}

// DeviceTypeDefinitionOf returns the snapshot's definition of a device
// type, or (nil, false) when the snapshot has none. The definition is the
// caller's own deep copy: a change to it does not reach the module's table
// (review II, R2-P6-api-1316).
//
// Mirrors matter.js ModelLookups.deviceTypeOf (packages/model/src/logic/
// device-types/ModelLookups.ts).
func DeviceTypeDefinitionOf(id datatype.DeviceTypeID) (*DeviceTypeDefinition, bool) {
	dt, ok := deviceTypeDefinitions[id]
	if !ok {
		return nil, false
	}
	return dt.clone(), true
}

// clone is a deep copy of d.
func (d *DeviceTypeDefinition) clone() *DeviceTypeDefinition {
	if d == nil {
		return nil
	}
	c := *d
	c.Conditions = slices.Clone(d.Conditions)
	c.Requirements = cloneRequirements(d.Requirements)
	return &c
}

// cloneRequirements is a deep copy of rs.
func cloneRequirements(rs []DeviceTypeRequirement) []DeviceTypeRequirement {
	if rs == nil {
		return nil
	}
	out := make([]DeviceTypeRequirement, len(rs))
	for n := range rs {
		out[n] = rs[n]
		out[n].Conformance = rs[n].Conformance.clone()
		out[n].Requirements = cloneRequirements(rs[n].Requirements)
	}
	return out
}

// clone is a deep copy of c.
func (c Conformance) clone() Conformance {
	if c.Choice != nil {
		choice := *c.Choice
		c.Choice = &choice
	}
	if c.Args != nil {
		args := make([]Conformance, len(c.Args))
		for n := range c.Args {
			args[n] = c.Args[n].clone()
		}
		c.Args = args
	}
	return c
}

// BaseDeviceTypes returns the device types classified "base" — the Base
// device type, whose requirements apply to every endpoint that lists a
// device type and whose conditions every device type may name. The slice
// and the definitions are the caller's own deep copies.
//
// Mirrors matter.js ModelLookups.baseDeviceTypes.
func BaseDeviceTypes() []*DeviceTypeDefinition {
	out := make([]*DeviceTypeDefinition, len(baseDeviceTypeDefinitions))
	for n, d := range baseDeviceTypeDefinitions {
		out[n] = d.clone()
	}
	return out
}

// DeviceTypeConditions returns the conditions a device type declares
// itself, in declaration order, or nil for an unknown device type; the
// slice is the caller's own.
func DeviceTypeConditions(id datatype.DeviceTypeID) []Condition {
	dt, ok := deviceTypeDefinitions[id]
	if !ok {
		return nil
	}
	return slices.Clone(dt.Conditions)
}

// DeviceTypeConditionScope returns every condition the requirements of a
// device type may name unqualified: its own, those of the device types it
// derives from, and the Base device type's — each spelled as declared, the
// nearest declaration winning. Nil for an unknown device type.
//
// Mirrors matter.js RequirementResolver.conditionsOf, without its qualified
// ("Declarer.Condition") keys (packages/model/src/logic/
// RequirementResolver.ts).
func DeviceTypeConditionScope(id datatype.DeviceTypeID) []Condition {
	dt, ok := deviceTypeDefinitions[id]
	if !ok {
		return nil
	}
	return conditionScopeOf(dt)
}

// conditionScopeOf is DeviceTypeConditionScope for a definition (the Base
// device type included, which has no id).
func conditionScopeOf(dt *DeviceTypeDefinition) []Condition {
	byKey := map[string]Condition{}
	var order []string
	add := func(name Condition) {
		key := strings.ToLower(string(name))
		if _, seen := byKey[key]; !seen {
			order = append(order, key)
		}
		byKey[key] = name
	}
	for _, b := range baseDeviceTypeDefinitions {
		for _, c := range b.Conditions {
			add(c)
		}
	}
	var lineage []*DeviceTypeDefinition
	seen := map[string]bool{}
	for cur := dt; cur != nil && !seen[cur.Name]; cur = deviceTypeNamed(cur.Base) {
		seen[cur.Name] = true
		lineage = append(lineage, cur)
	}
	// Farthest base first, so a nearer declaration of the same name wins.
	for i := len(lineage) - 1; i >= 0; i-- {
		for _, c := range lineage[i].Conditions {
			add(c)
		}
	}
	out := make([]Condition, 0, len(order))
	for _, key := range order {
		out = append(out, byKey[key])
	}
	return out
}

// ConditionScopeOf is [DeviceTypeConditionScope] for a definition, so the
// Base device type (no id) answers too.
func ConditionScopeOf(dt *DeviceTypeDefinition) []Condition {
	if dt == nil {
		return nil
	}
	return conditionScopeOf(dt)
}

// deviceTypeNamed returns the device type named name, or nil — for the
// empty name too. A device type derives only from another with an id.
func deviceTypeNamed(name string) *DeviceTypeDefinition {
	for _, dt := range deviceTypeDefinitions {
		if dt.Name == name {
			return dt
		}
	}
	return nil
}

// DeviceTypeClusterRequirement returns a device type's requirement of
// clusterID on one side (RequirementServerCluster or
// RequirementClientCluster), with its nested element requirements, or
// (zero, false) when the device type states none.
func DeviceTypeClusterRequirement(deviceType datatype.DeviceTypeID, clusterID datatype.ClusterID, side RequirementElement) (DeviceTypeRequirement, bool) {
	dt, ok := deviceTypeDefinitions[deviceType]
	if !ok {
		return DeviceTypeRequirement{}, false
	}
	for i := range dt.Requirements {
		if r := &dt.Requirements[i]; r.Element == side && r.Referent.Resolved && r.Referent.ID == uint32(clusterID) {
			return *r, true
		}
	}
	return DeviceTypeRequirement{}, false
}

// DeviceTypeElementRequirements returns the feature, attribute, command and
// event requirements a device type states for its server cluster clusterID,
// in declaration order — what an endpoint of the type must (or must not)
// offer on that cluster beyond the cluster's own conformance. Nil when the
// device type states none.
func DeviceTypeElementRequirements(deviceType datatype.DeviceTypeID, clusterID datatype.ClusterID) []DeviceTypeRequirement {
	r, ok := DeviceTypeClusterRequirement(deviceType, clusterID, RequirementServerCluster)
	if !ok {
		return nil
	}
	var out []DeviceTypeRequirement
	for i := range r.Requirements {
		switch n := &r.Requirements[i]; n.Element {
		case RequirementFeature, RequirementAttribute, RequirementCommand, RequirementEvent:
			out = append(out, *n)
		default:
		}
	}
	return out
}

// ClusterFeature is one feature of a cluster: its code, its bit in the
// FeatureMap and its title (matter.js FeatureModel title, "Lighting" for
// OnOff's LT).
type ClusterFeature struct {
	Name  string
	Bit   uint8
	Title string
}

// ClusterFeatures returns a cluster's features in bit order, or nil for a
// cluster without features or unknown to the snapshot; the slice is the
// caller's own.
func ClusterFeatures(clusterID datatype.ClusterID) []ClusterFeature {
	return slices.Clone(clusterFeatures[clusterID])
}

// ClusterFeatureNames decodes a FeatureMap value into the codes of the
// features it sets, in bit order. A set bit the snapshot defines no
// feature for is skipped.
//
// Mirrors matter.js ClusterModel.supportedFeatures read from a FeatureMap.
func ClusterFeatureNames(clusterID datatype.ClusterID, featureMap uint32) []string {
	var out []string
	for _, f := range clusterFeatures[clusterID] {
		if f.Bit < 32 && featureMap&(1<<f.Bit) != 0 {
			out = append(out, f.Name)
		}
	}
	return out
}

// ClusterClassification returns a cluster's effective classification —
// [ClusterClassApplication], [ClusterClassEndpoint] (an endpoint utility)
// or [ClusterClassNode] (a node utility) — or ("", false) for a cluster the
// snapshot does not classify.
//
// Mirrors matter.js ClusterModel.effectiveClassification (Core § 7.10.8).
func ClusterClassification(clusterID datatype.ClusterID) (ClusterClass, bool) {
	c, ok := clusterClassifications[clusterID]
	return c, ok
}

// ClusterBindable reports whether a Binding entry may direct a client of
// the cluster: false only for a cluster whose own mechanism chooses its
// peer (OTA Software Update Provider, WebRTC Transport Provider …). Such a
// client does not count for Base's Client condition.
//
// Mirrors matter.js ClusterModel.effectiveBindable.
func ClusterBindable(clusterID datatype.ClusterID) bool {
	_, unbindable := unbindableClusters[clusterID]
	return !unbindable
}
