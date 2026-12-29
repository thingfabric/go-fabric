// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"iter"
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Model lookups of device type validation: what every validation reads of
// the schema's device-type layer, resolved once. Mirrors matter.js
// ModelLookups (packages/model/src/logic/device-types/ModelLookups.ts) and
// RequirementResolver (packages/model/src/logic/RequirementResolver.ts).

// dtCondition is a condition and the device type declaring it.
type dtCondition struct {
	declarer string
	name     string
}

// dtModel is the model a validation resolves device types and clusters in:
// the schema's generated device-type layer, or, in tests, a synthetic one
// (as matter.js's DeviceTypeValidationPass takes a MatterModel).
type dtModel struct {
	// deviceTypes are the device types with an id; base the device types
	// classified "base".
	deviceTypes map[datatype.DeviceTypeID]*schema.DeviceTypeDefinition
	base        []*schema.DeviceTypeDefinition
	// features, classification and bindable answer for a cluster id.
	features       func(cluster datatype.ClusterID) []schema.ClusterFeature
	classification func(cluster datatype.ClusterID) schema.ClusterClass
	bindable       func(cluster datatype.ClusterID) bool
}

// standardDTModel is the model of a Matter version.
func standardDTModel(p *schema.VersionProfile) *dtModel {
	m := &dtModel{
		deviceTypes: map[datatype.DeviceTypeID]*schema.DeviceTypeDefinition{},
		base:        p.BaseDeviceTypes(),
		features:    p.ClusterFeatures,
		classification: func(cluster datatype.ClusterID) schema.ClusterClass {
			c, _ := p.ClusterClassification(cluster)
			return c
		},
		bindable: p.ClusterBindable,
	}
	for id := range p.DeviceTypes() {
		if dt, ok := p.DeviceTypeDefinitionOf(id); ok {
			m.deviceTypes[id] = dt
		}
	}
	return m
}

// all lists the base device types and every device type, in id order.
func (m *dtModel) all() []*schema.DeviceTypeDefinition {
	ids := make([]datatype.DeviceTypeID, 0, len(m.deviceTypes))
	for id := range m.deviceTypes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := append([]*schema.DeviceTypeDefinition(nil), m.base...)
	for _, id := range ids {
		out = append(out, m.deviceTypes[id])
	}
	return out
}

// dtLookups holds the lookups shared by every validation in one model.
type dtLookups struct {
	m           *dtModel
	byName      map[string]*schema.DeviceTypeDefinition
	aggregator  *schema.DeviceTypeDefinition
	bridgedNode *schema.DeviceTypeDefinition
	// common are the conditions every device type's requirements may name:
	// each as "Declarer.Condition", those of the Base device type by their
	// name alone as well.
	common conditionNames
	// scopes are the conditions of each device type of the model.
	scopes map[*schema.DeviceTypeDefinition]*dtScope
}

// conditionNames are conditions by the name an expression gives them, in
// lower case.
type conditionNames map[string]dtCondition

func (n conditionNames) add(name string, c dtCondition) { n[strings.ToLower(name)] = c }

// dtScope is what a device type's requirements may name beside the common
// conditions.
type dtScope struct {
	// lineage are the conditions the type and those it derives from
	// declare, by name; they go before a common one of the same name.
	lineage conditionNames
	// unqualified are the declared spellings reachable by name alone, names
	// those reachable with a qualifier as well.
	unqualified, names map[string]bool
}

// lookupsByVersion are the lookups of the versions' models, by profile.
var lookupsByVersion sync.Map

// deviceTypeLookups returns the lookups of the model of p's Matter version,
// built on first use.
func deviceTypeLookups(p *schema.VersionProfile) *dtLookups {
	if l, ok := lookupsByVersion.Load(p); ok {
		return l.(*dtLookups) //nolint:errcheck,forcetypeassert // the map's one value type
	}
	l, _ := lookupsByVersion.LoadOrStore(p, buildDeviceTypeLookups(standardDTModel(p)))
	return l.(*dtLookups) //nolint:errcheck,forcetypeassert // the map's one value type
}

func buildDeviceTypeLookups(m *dtModel) *dtLookups {
	all := m.all()
	l := &dtLookups{
		m: m, byName: make(map[string]*schema.DeviceTypeDefinition, len(all)),
		common: conditionNames{}, scopes: make(map[*schema.DeviceTypeDefinition]*dtScope, len(all)),
	}
	for _, dt := range all {
		l.byName[dt.Name] = dt
		for _, name := range dt.Conditions {
			c := dtCondition{declarer: dt.Name, name: string(name)}
			l.common.add(dt.Name+"."+c.name, c)
			if dt.Classification == schema.DeviceClassBase {
				l.common.add(c.name, c)
			}
		}
	}
	l.aggregator, l.bridgedNode = l.byName["Aggregator"], l.byName["BridgedNode"]
	for _, dt := range all {
		l.scopes[dt] = l.scopeOf(dt)
	}
	return l
}

// scopeOf builds the scope of dt: its own declaration of a name wins over
// that of a type it derives from.
func (l *dtLookups) scopeOf(dt *schema.DeviceTypeDefinition) *dtScope {
	s := &dtScope{lineage: conditionNames{}, unqualified: map[string]bool{}, names: map[string]bool{}}
	var lineage []*schema.DeviceTypeDefinition
	for cur := dt; cur != nil && !slices.Contains(lineage, cur); cur = l.byName[cur.Base] {
		lineage = append(lineage, cur)
	}
	for _, d := range slices.Backward(lineage) {
		for _, name := range d.Conditions {
			s.lineage.add(string(name), dtCondition{declarer: d.Name, name: string(name)})
		}
	}
	for name, c := range l.conditionsOf(s) {
		s.names[c.name] = true
		if !strings.Contains(name, ".") {
			s.unqualified[c.name] = true
		}
	}
	return s
}

// conditionsOf are the conditions in scope s by name, a common one that a
// condition of the lineage hides left out; none for a type outside the
// model.
func (l *dtLookups) conditionsOf(s *dtScope) iter.Seq2[string, dtCondition] {
	return func(yield func(string, dtCondition) bool) {
		if s == nil {
			return
		}
		for name, c := range s.lineage {
			if !yield(name, c) {
				return
			}
		}
		for name, c := range l.common {
			if _, hidden := s.lineage[name]; !hidden && !yield(name, c) {
				return
			}
		}
	}
}

// condition is the condition name names in the scope of dt, whatever its
// case.
func (l *dtLookups) condition(dt *schema.DeviceTypeDefinition, name string) (dtCondition, bool) {
	s := l.scopes[dt]
	if s == nil {
		return dtCondition{}, false
	}
	name = strings.ToLower(name)
	c, ok := s.lineage[name]
	if !ok {
		c, ok = l.common[name]
	}
	return c, ok
}

// walkRequirements visits every requirement of a tree, depth first.
func walkRequirements(reqs []schema.DeviceTypeRequirement, visit func(*schema.DeviceTypeRequirement)) {
	for i := range reqs {
		visit(&reqs[i])
		walkRequirements(reqs[i].Requirements, visit)
	}
}

// componentOf resolves a component requirement to its device type, nil for
// every other kind of requirement (ModelLookups.componentOf).
func (l *dtLookups) componentOf(r *schema.DeviceTypeRequirement) *schema.DeviceTypeDefinition {
	if r.Element != schema.RequirementDeviceType || !r.Referent.Resolved {
		return nil
	}
	return l.m.deviceTypes[datatype.DeviceTypeID(r.Referent.ID)]
}

// componentsDeclaredBy is ModelLookups.componentsDeclaredBy: whether a
// device type states a component requirement, which makes its endpoint
// composed.
func componentsDeclaredBy(dt *schema.DeviceTypeDefinition) bool {
	for i := range dt.Requirements {
		if dt.Requirements[i].Element == schema.RequirementDeviceType {
			return true
		}
	}
	return false
}

// namesIn answers schema.FeatureContext: the names an expression may
// mention, and those of them that are true.
type namesIn struct {
	defined   func(name string) bool
	supported map[string]bool
}

func (n namesIn) Defined(name string) bool   { return n.defined(name) }
func (n namesIn) Supported(name string) bool { return n.supported[name] }

// requirementApplicability is matter.js requirementApplicability
// (packages/model/src/logic/RequirementApplicability.ts): the conformance
// evaluated with the true names as supported features and the known names
// as defined ones, so an unknown name leaves it conditional.
func (l *dtLookups) requirementApplicability(r *schema.DeviceTypeRequirement, trueNames map[string]bool, known func(name string) bool) schema.Applicability {
	return r.Conformance.Applicability(namesIn{defined: known, supported: trueNames})
}

// applicabilityOf is DeviceTypeConformance.ts applicabilityOf: a condition
// alone never disallows — None is answered only when the features of the
// conformance forbid the element whatever the conditions; otherwise it is
// Conditional, which is not judged.
func (l *dtLookups) applicabilityOf(r *schema.DeviceTypeRequirement, trueNames map[string]bool, s reqScope) schema.Applicability {
	a := l.requirementApplicability(r, trueNames, l.known(s))
	s.dt = nil // the features alone
	if a == schema.ApplicabilityNone && l.requirementApplicability(r, trueNames, l.known(s)) != schema.ApplicabilityNone {
		return schema.ApplicabilityConditional
	}
	return a
}

// reqScope is RequirementResolver.EndpointScope: the device type whose
// conditions and the cluster whose features a requirement's conformance
// may name.
type reqScope struct {
	dt         *schema.DeviceTypeDefinition
	cluster    datatype.ClusterID
	hasCluster bool
	// unknown are names the endpoint's scope cannot answer yet: left out
	// of the known names, so a conformance naming one is conditional.
	unknown map[string]bool
}

// known tells what a conformance expression in scope s may mention without a
// qualifier — the cluster's features and the conditions of the device type,
// none for a nil one, a component this model does not know; a requirement
// with any other name in it is not judged (ModelLookups.knownNamesOf).
func (l *dtLookups) known(s reqScope) func(name string) bool {
	var features []schema.ClusterFeature
	if s.hasCluster {
		features = l.m.features(s.cluster)
	}
	var conditions map[string]bool
	if scope := l.scopes[s.dt]; scope != nil {
		conditions = scope.unqualified
	}
	return func(name string) bool {
		if s.unknown[name] {
			return false
		}
		return conditions[name] || slices.ContainsFunc(features, func(f schema.ClusterFeature) bool { return f.Name == name })
	}
}

// inScope tells the declared names of every condition in a device type's
// scope, qualified entries included — the known names a condition
// requirement's own conformance is judged with
// (ConditionAssertions.ts ScopeConditions #assertionsOf); unknown as in
// [reqScope].
func (l *dtLookups) inScope(dt *schema.DeviceTypeDefinition, unknown map[string]bool) func(name string) bool {
	s := l.scopes[dt]
	return func(name string) bool { return s != nil && s.names[name] && !unknown[name] }
}

// resolveStated is ConditionAssertions resolveStated: a stated condition
// name resolved in the scopes of the endpoint's device types, exactly as
// declared (a qualified name as "Declarer.Condition"); otherwise the
// declared spelling of a name that matches regardless of case is the
// suggestion.
func (l *dtLookups) resolveStated(scopes []*schema.DeviceTypeDefinition, name string) (resolved, suggestion string) {
	for _, dt := range scopes {
		c, ok := l.condition(dt, name)
		if !ok {
			continue
		}
		declared := c.name
		if strings.Contains(name, ".") {
			declared = c.declarer + "." + c.name
		}
		if declared == name {
			return c.name, ""
		}
		if suggestion == "" {
			suggestion = declared
		}
	}
	return "", suggestion
}

// classConditions are the conditions a device type's classification alone
// makes true of an endpoint that lists it (ConditionAssertions.ts
// StructuralCondition).
func classConditions(dt *schema.DeviceTypeDefinition) []schema.Condition {
	switch dt.Classification {
	case schema.DeviceClassNode:
		return []schema.Condition{schema.ConditionNode}
	case schema.DeviceClassApplication:
		return []schema.Condition{schema.ConditionApp}
	case schema.DeviceClassSimple:
		return []schema.Condition{schema.ConditionApp, schema.ConditionSimple}
	case schema.DeviceClassDynamic:
		return []schema.Condition{schema.ConditionApp, schema.ConditionDynamic}
	default:
		return nil
	}
}

// nameSet are names a conformance expression may mention: conditions and a
// cluster's features.
type nameSet map[string]bool

// add adds conditions.
func (n nameSet) add(conditions ...schema.Condition) {
	for _, c := range conditions {
		n[string(c)] = true
	}
}

// interfaceConditions maps a NetworkCommissioning feature to the network
// interface condition it makes true (ConditionAssertions.ts
// interfaceConditions).
var interfaceConditions = map[string]schema.Condition{"WI": schema.ConditionWiFi, "TH": schema.ConditionThread, "ET": schema.ConditionEthernet}

const networkCommissioningClusterID datatype.ClusterID = 0x0031
