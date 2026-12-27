// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/model/src/logic/device-types/ConditionAssertions.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/model/src/logic/device-types/DeviceTypeConformance.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/model/src/logic/device-types/ResolvedEndpoint.ts (matter.js) — pin lifts are followed function by function.

package endpoint

import (
	"fmt"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Device type validation: the port of matter.js's DeviceTypeConformance
// (packages/model/src/logic/device-types/DeviceTypeConformance.ts) with the
// condition derivation of ConditionAssertions.ts and the endpoint facts of
// ResolvedEndpoint.ts. Endpoints are identified by their id; dtFacts is
// matter.js's DeviceTypeFacts, answered for every [DeviceTypeSubject] by
// subjectFacts (devicetype_subject.go) — an assembled Topology's and a
// client view's alike.
//
// What is judged, and how, is matter.js's docs/DEVICE_TYPE_VALIDATION.md:
// mandatory and disallowed server and client clusters; the feature,
// attribute, command and event requirements nested in a server cluster the
// endpoint carries; component device types (counts, instances, choices,
// the component's own requirements); Descendant condition counts;
// singleton placement; and stated condition names that name no condition.
// A condition never disallows; a provisional element is never missing;
// Base's requirements only ever make something mandatory; a requirement
// whose conformance names something unknown is not judged.

// dtFacts is all the validation knows of the topology, so it runs on an
// assembled tree and on a test's alike (matter.js DeviceTypeFacts). It must
// know every endpoint number it returns.
type dtFacts interface {
	parentOf(ep datatype.EndpointNumber) (datatype.EndpointNumber, bool)
	partsOf(ep datatype.EndpointNumber) []datatype.EndpointNumber
	deviceTypeIDs(ep datatype.EndpointNumber) []datatype.DeviceTypeID
	serverClusters(ep datatype.EndpointNumber) []datatype.ClusterID
	clientClusters(ep datatype.EndpointNumber) []datatype.ClusterID
	// features are the codes of the features ep's server cluster supports.
	features(ep datatype.EndpointNumber, cluster datatype.ClusterID) []string
	// supports reports whether ep's server cluster implements the
	// attribute, command or event with that id.
	supports(ep datatype.EndpointNumber, cluster datatype.ClusterID, element schema.RequirementElement, id uint32) bool
	// judgeable reports whether a requirement of element nested in ep's
	// server cluster can be judged: false while the cluster's FeatureMap,
	// or the list the element is read from, is unknown — a client view
	// still reading its peer (DeviceTypeSubject).
	judgeable(ep datatype.EndpointNumber, cluster datatype.ClusterID, element schema.RequirementElement) bool
	statedConditions(ep datatype.EndpointNumber) []string
	nodeConditions(nodeEp datatype.EndpointNumber) []string
	describe(ep datatype.EndpointNumber) string
}

// dtPass is one validation pass (matter.js DeviceTypeValidationPass): the
// facts it reads and what its checks share.
type dtPass struct {
	facts       dtFacts
	l           *dtLookups
	resolved    map[datatype.EndpointNumber]*dtResolved
	collections map[datatype.EndpointNumber]*dtScopeConditions
	appCounts   map[datatype.EndpointNumber]map[datatype.DeviceTypeID]int
	components  map[datatype.EndpointNumber]map[*schema.DeviceTypeDefinition][]*dtComponent
	failures    map[datatype.EndpointNumber]map[*schema.DeviceTypeRequirement][]DeviceTypeViolation
	singletons  map[datatype.EndpointNumber]map[datatype.ClusterID]*dtSingleton
}

func newDTPass(facts dtFacts, l *dtLookups) *dtPass {
	return &dtPass{
		facts:       facts,
		l:           l,
		resolved:    map[datatype.EndpointNumber]*dtResolved{},
		collections: map[datatype.EndpointNumber]*dtScopeConditions{},
		appCounts:   map[datatype.EndpointNumber]map[datatype.DeviceTypeID]int{},
		components:  map[datatype.EndpointNumber]map[*schema.DeviceTypeDefinition][]*dtComponent{},
		failures:    map[datatype.EndpointNumber]map[*schema.DeviceTypeRequirement][]DeviceTypeViolation{},
		singletons:  map[datatype.EndpointNumber]map[datatype.ClusterID]*dtSingleton{},
	}
}

// --- ResolvedEndpoint ----------------------------------------------------------

// dtResolved is ResolvedEndpoint: the facts of one endpoint resolved in
// the model.
type dtResolved struct {
	ep          datatype.EndpointNumber
	deviceTypes []*schema.DeviceTypeDefinition
	servers     map[datatype.ClusterID]bool
	clients     map[datatype.ClusterID]bool
	features    map[datatype.ClusterID][]string
	children    []datatype.EndpointNumber
	scope       []datatype.EndpointNumber
	scopeSet    map[datatype.EndpointNumber]bool
	scopeBuilt  bool
	p           *dtPass
}

func (p *dtPass) of(ep datatype.EndpointNumber) *dtResolved {
	if r, ok := p.resolved[ep]; ok {
		return r
	}
	r := &dtResolved{ep: ep, p: p, servers: map[datatype.ClusterID]bool{}, clients: map[datatype.ClusterID]bool{}, features: map[datatype.ClusterID][]string{}}
	listed := map[datatype.DeviceTypeID]bool{}
	for _, id := range p.facts.deviceTypeIDs(ep) {
		// An unknown device type has no requirements here. A repeated one
		// counts once — toward Base's Duplicate condition, where matter.js
		// tallies each endpoint's application device types as a set
		// (packages/model/src/logic/device-types/ConditionAssertions.ts:715-727
		// applicationDeviceTypeIdsOf returns a Set, tallied at :699-703, at
		// 2fc8945be), and in what the endpoint is judged against.
		if dt, ok := p.l.m.deviceTypes[id]; ok && !listed[id] {
			listed[id] = true
			r.deviceTypes = append(r.deviceTypes, dt)
		}
	}
	for _, c := range p.facts.serverClusters(ep) {
		r.servers[c] = true
	}
	for _, c := range p.facts.clientClusters(ep) {
		r.clients[c] = true
	}
	r.children = p.facts.partsOf(ep)
	p.resolved[ep] = r
	return r
}

// featuresOf reads the FeatureMap of a server cluster, as codes.
func (r *dtResolved) featuresOf(cluster datatype.ClusterID) []string {
	if !r.servers[cluster] {
		return nil
	}
	if f, ok := r.features[cluster]; ok {
		return f
	}
	f := r.p.facts.features(r.ep, cluster)
	r.features[cluster] = f
	return f
}

// hasApplicationServer is Base's Server condition.
func (r *dtResolved) hasApplicationServer() bool {
	for c := range r.servers {
		if r.p.l.m.classification(c) == schema.ClusterClassApplication {
			return true
		}
	}
	return false
}

// hasBindableApplicationClient is Base's Client condition as matter.js
// interprets it: an application client counts only if a binding can direct it.
func (r *dtResolved) hasBindableApplicationClient() bool {
	for c := range r.clients {
		if r.p.l.m.classification(c) == schema.ClusterClassApplication && r.p.l.m.bindable(c) {
			return true
		}
	}
	return false
}

// isNodeEndpoint tells whether a node scope starts here.
func (r *dtResolved) isNodeEndpoint() bool {
	for _, dt := range r.deviceTypes {
		if dt.Classification == schema.DeviceClassNode {
			return true
		}
	}
	return false
}

// composesFullFamily: the endpoint's PartsList holds every descendant.
func (r *dtResolved) composesFullFamily() bool {
	for _, dt := range r.deviceTypes {
		if dt.Composition == schema.CompositionFullFamily {
			return true
		}
	}
	return false
}

// compositionScope is the endpoints the PartsList reaches within the node
// scope: children for the tree pattern, descendants for full-family,
// never entering a node endpoint below.
func (r *dtResolved) compositionScope() []datatype.EndpointNumber {
	if r.scopeBuilt {
		return r.scope
	}
	full := r.composesFullFamily()
	var visit func(ep datatype.EndpointNumber)
	visit = func(ep datatype.EndpointNumber) {
		for _, child := range r.p.of(ep).children {
			if r.p.of(child).isNodeEndpoint() {
				continue
			}
			r.scope = append(r.scope, child)
			if full {
				visit(child)
			}
		}
	}
	visit(r.ep)
	r.scopeSet = map[datatype.EndpointNumber]bool{}
	for _, ep := range r.scope {
		r.scopeSet[ep] = true
	}
	r.scopeBuilt = true
	return r.scope
}

func (r *dtResolved) composes(ep datatype.EndpointNumber) bool {
	r.compositionScope()
	return r.scopeSet[ep]
}

func (r *dtResolved) listsDeviceType(id datatype.DeviceTypeID) bool {
	for _, dt := range r.deviceTypes {
		if dt.ID == id {
			return true
		}
	}
	return false
}

// --- ConditionAssertions -----------------------------------------------------------

// nodeEndpointOf: the closest endpoint at or above ep whose device type is
// classified a node; false when ep belongs to no node scope.
func (p *dtPass) nodeEndpointOf(ep datatype.EndpointNumber) (datatype.EndpointNumber, bool) {
	for cur := ep; ; {
		if p.of(cur).isNodeEndpoint() {
			return cur, true
		}
		parent, ok := p.facts.parentOf(cur)
		if !ok {
			return 0, false
		}
		cur = parent
	}
}

// treeRootOf: the root of ep's tree.
func (p *dtPass) treeRootOf(ep datatype.EndpointNumber) datatype.EndpointNumber {
	for {
		parent, ok := p.facts.parentOf(ep)
		if !ok {
			return ep
		}
		ep = parent
	}
}

// isInScope: whether ep is in the node scope of nodeEp — no node endpoint
// between them.
func (p *dtPass) isInScope(ep, nodeEp datatype.EndpointNumber) bool {
	for cur := ep; cur != nodeEp; {
		parent, ok := p.facts.parentOf(cur)
		if !ok || p.of(cur).isNodeEndpoint() {
			return false
		}
		cur = parent
	}
	return true
}

// nodeScopeOf stops at the next node endpoint, which has a scope of its own.
func (p *dtPass) nodeScopeOf(nodeEp datatype.EndpointNumber) []datatype.EndpointNumber {
	scope := []datatype.EndpointNumber{nodeEp}
	var visit func(ep datatype.EndpointNumber)
	visit = func(ep datatype.EndpointNumber) {
		for _, child := range p.of(ep).children {
			if p.of(child).isNodeEndpoint() {
				continue
			}
			scope = append(scope, child)
			visit(child)
		}
	}
	visit(nodeEp)
	return scope
}

// applicationDeviceTypeIDs: the endpoint's application device types.
func applicationDeviceTypeIDs(r *dtResolved) []datatype.DeviceTypeID {
	var ids []datatype.DeviceTypeID
	for _, dt := range r.deviceTypes {
		switch dt.Classification {
		case schema.DeviceClassApplication, schema.DeviceClassSimple, schema.DeviceClassDynamic:
			ids = append(ids, dt.ID)
		default:
		}
	}
	return ids
}

// isDuplicate is Base's Duplicate condition, a sibling of the same kind
// (ConditionAssertions.isDuplicate).
func (p *dtPass) isDuplicate(ep datatype.EndpointNumber) bool {
	parent, ok := p.facts.parentOf(ep)
	if !ok {
		return false
	}
	own := applicationDeviceTypeIDs(p.of(ep))
	if len(own) == 0 {
		return false
	}
	counts, ok := p.appCounts[parent]
	if !ok {
		counts = map[datatype.DeviceTypeID]int{}
		for _, child := range p.of(parent).children {
			for _, id := range applicationDeviceTypeIDs(p.of(child)) {
				counts[id]++
			}
		}
		p.appCounts[parent] = counts
	}
	for _, id := range own {
		if counts[id] > 1 {
			return true
		}
	}
	return false
}

// ownStructuralConditions are the structural conditions ep's own facts
// decide: all but Duplicate.
func (p *dtPass) ownStructuralConditions(ep datatype.EndpointNumber) nameSet {
	r := p.of(ep)
	conds := nameSet{}
	for _, dt := range r.deviceTypes {
		conds.add(classConditions(dt)...)
		if componentsDeclaredBy(dt) {
			conds.add(schema.ConditionComposed)
		}
	}
	if r.hasApplicationServer() {
		conds.add(schema.ConditionServer)
	}
	if r.hasBindableApplicationClient() {
		conds.add(schema.ConditionClient)
	}
	return conds
}

// conditionScopesOf: the device types whose conditions a stated name
// resolves in — the endpoint's, or Base's when it lists none.
func (p *dtPass) conditionScopesOf(ep datatype.EndpointNumber) []*schema.DeviceTypeDefinition {
	if dts := p.of(ep).deviceTypes; len(dts) > 0 {
		return dts
	}
	return p.l.m.base
}

// statedConditions are the conditions ep states, as declared.
func (p *dtPass) statedConditions(ep datatype.EndpointNumber) []string {
	var out []string
	for _, name := range p.facts.statedConditions(ep) {
		if c, _ := p.l.resolveStated(p.conditionScopesOf(ep), name); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// unknownStated is ConditionAssertions.unknownNames.
func (p *dtPass) unknownStated(ep datatype.EndpointNumber) []DeviceTypeViolation {
	var out []DeviceTypeViolation
	first := ""
	if dts := p.of(ep).deviceTypes; len(dts) > 0 {
		first = dts[0].Name
	}
	for _, name := range p.facts.statedConditions(ep) {
		c, suggestion := p.l.resolveStated(p.conditionScopesOf(ep), name)
		if c != "" {
			continue
		}
		detail := fmt.Sprintf("Unknown condition %q", name)
		if suggestion != "" {
			detail += fmt.Sprintf("; did you mean %q?", suggestion)
		}
		out = append(out, DeviceTypeViolation{DeviceType: first, Requirement: name, Kind: ViolationUnknownCondition, Detail: detail})
	}
	return out
}

// dtAssertion is a condition requirement found to apply: its condition is now
// to be set.
type dtAssertion struct {
	req       *schema.DeviceTypeRequirement
	owner     string
	declarer  string
	condition string
}

// dtScopeConditions answers "does this condition hold here" for one node scope
// and remembers the answers (ConditionAssertions ScopeConditions).
type dtScopeConditions struct {
	p              *dtPass
	nodeEp         datatype.EndpointNumber
	nodeConditions map[string]bool
	// unknownNodeConditions are the network-interface conditions the scope
	// cannot answer yet: a NetworkCommissioning server's FeatureMap has not
	// arrived, and no other server establishes them. A conformance naming
	// one is left conditional, as a requirement nested in a cluster whose
	// FeatureMap is unknown is ([ClusterShape]).
	unknownNodeConditions map[string]bool
	underived             map[datatype.EndpointNumber]map[string]bool
	assertions            map[datatype.EndpointNumber][]dtAssertion
	conditions            map[datatype.EndpointNumber]map[string]bool
	// rootAsserted are the names among the node endpoint's conditions that
	// hold only because an endpoint of the scope asserts them at Root
	// (ConditionAssertions ScopeConditions #rootAsserted).
	rootAsserted map[string]bool
}

func (p *dtPass) collect(nodeEp datatype.EndpointNumber) *dtScopeConditions {
	if c, ok := p.collections[nodeEp]; ok {
		return c
	}
	c := &dtScopeConditions{
		p: p, nodeEp: nodeEp,
		underived:    map[datatype.EndpointNumber]map[string]bool{},
		assertions:   map[datatype.EndpointNumber][]dtAssertion{},
		conditions:   map[datatype.EndpointNumber]map[string]bool{},
		rootAsserted: map[string]bool{},
	}
	p.collections[nodeEp] = c
	return c
}

// nodeConditionsOf: what the node's configuration answers — the facts'
// node conditions and the network interfaces a NetworkCommissioning server
// in the node scope supports. A NetworkCommissioning server whose
// FeatureMap is not known leaves the interface conditions no other source
// makes true unknown ([dtScopeConditions.unknownNodeConditionsOf]), not
// false.
func (s *dtScopeConditions) nodeConditionsOf() map[string]bool {
	if s.nodeConditions != nil {
		return s.nodeConditions
	}
	conds := nameSet{}
	for _, c := range s.p.facts.nodeConditions(s.nodeEp) {
		conds[c] = true
	}
	featuresUnknown := false
	for _, ep := range s.p.nodeScopeOf(s.nodeEp) {
		r := s.p.of(ep)
		if r.servers[networkCommissioningClusterID] && !s.p.facts.judgeable(ep, networkCommissioningClusterID, schema.RequirementFeature) {
			featuresUnknown = true
			continue
		}
		for _, f := range r.featuresOf(networkCommissioningClusterID) {
			if c, ok := interfaceConditions[f]; ok {
				conds.add(c)
			}
		}
	}
	unknown := nameSet{}
	if featuresUnknown {
		for _, c := range interfaceConditions {
			if !conds[string(c)] {
				unknown.add(c)
			}
		}
	}
	s.nodeConditions = conds
	s.unknownNodeConditions = unknown
	return conds
}

// unknownNodeConditionsOf: the node conditions the scope cannot answer
// yet (unknownNodeConditions).
func (s *dtScopeConditions) unknownNodeConditionsOf() map[string]bool {
	s.nodeConditionsOf()
	return s.unknownNodeConditions
}

// unknownConditionsOf: the conditions ep's node scope cannot answer yet;
// none outside a node scope.
func (p *dtPass) unknownConditionsOf(ep datatype.EndpointNumber) map[string]bool {
	nodeEp, ok := p.nodeEndpointOf(ep)
	if !ok {
		return nil
	}
	return p.collect(nodeEp).unknownNodeConditionsOf()
}

// underivedOf: structural, node and stated conditions of ep.
func (s *dtScopeConditions) underivedOf(ep datatype.EndpointNumber) map[string]bool {
	if u, ok := s.underived[ep]; ok {
		return u
	}
	u := s.p.ownStructuralConditions(ep)
	if s.p.isDuplicate(ep) {
		u.add(schema.ConditionDuplicate)
	}
	for c := range s.nodeConditionsOf() {
		u[c] = true
	}
	for _, c := range s.p.statedConditions(ep) {
		u[c] = true
	}
	s.underived[ep] = u
	return u
}

// assertionsOf: the condition requirements of ep's device types whose
// conformance is mandatory for ep's underived conditions.
func (s *dtScopeConditions) assertionsOf(ep datatype.EndpointNumber) []dtAssertion {
	if a, ok := s.assertions[ep]; ok {
		return a
	}
	var out []dtAssertion
	names := s.underivedOf(ep)
	unknown := s.unknownNodeConditionsOf()
	for _, dt := range s.p.of(ep).deviceTypes {
		known := s.p.l.inScope(dt, unknown)
		for i := range dt.Requirements {
			r := &dt.Requirements[i]
			if r.Element != schema.RequirementCondition || !r.Referent.Resolved {
				continue
			}
			if s.p.l.requirementApplicability(r, names, known) == schema.ApplicabilityMandatory {
				out = append(out, dtAssertion{req: r, owner: dt.Name, declarer: r.Referent.Declarer, condition: r.Referent.Name})
			}
		}
	}
	s.assertions[ep] = out
	return out
}

func (s *dtScopeConditions) inScope(ep datatype.EndpointNumber) bool {
	return s.p.isInScope(ep, s.nodeEp)
}

// conditionsOf: the conditions true for ep; none outside the node scope.
func (s *dtScopeConditions) conditionsOf(ep datatype.EndpointNumber) map[string]bool {
	if c, ok := s.conditions[ep]; ok {
		return c
	}
	conds := map[string]bool{}
	if s.inScope(ep) {
		conds = s.assertedOn(ep)
	}
	s.conditions[ep] = conds
	return conds
}

// rootAssertedOf is ConditionAssertions Collection.rootAssertedOf: the
// names among ep's conditions that hold only because an endpoint of the
// node scope asserts them at Root; none for any endpoint but the node
// endpoint. Mirrors packages/model/src/logic/device-types/
// ConditionAssertions.ts:411-417 at 2fc8945be.
func (s *dtScopeConditions) rootAssertedOf(ep datatype.EndpointNumber) map[string]bool {
	if ep != s.nodeEp {
		return nil
	}
	s.conditionsOf(ep)
	return s.rootAsserted
}

// assertedOn completes the conditions derived for ep by those device types set
// on it: its own at Self, those above it at Descendant, and at Root any in the
// scope. A condition set here sets no other. For rootAssertedOf it notes what
// is true by a Root assertion alone (#assertedOn,
// ConditionAssertions.ts:449-471 at 2fc8945be).
func (s *dtScopeConditions) assertedOn(ep datatype.EndpointNumber) map[string]bool {
	conds := map[string]bool{}
	for c := range s.underivedOf(ep) {
		conds[c] = true
	}
	for _, a := range s.assertionsOf(ep) {
		if a.req.Location == schema.LocationSelf {
			conds[a.condition] = true
		}
	}
	if ep == s.nodeEp {
		for _, other := range s.p.nodeScopeOf(s.nodeEp) {
			for _, a := range s.assertionsOf(other) {
				if a.req.Location == schema.LocationRoot {
					if !conds[a.condition] {
						s.rootAsserted[a.condition] = true
					}
					conds[a.condition] = true
				}
			}
		}
		return conds
	}
	own := s.p.of(ep)
	for composer, ok := s.p.facts.parentOf(ep); ok; composer, ok = s.p.facts.parentOf(composer) {
		for _, a := range s.assertionsOf(composer) {
			// Interpretation (matter.js): the assertion covers every
			// descendant of the declaring device type.
			if a.req.Location != schema.LocationDescendant {
				continue
			}
			if declarer := s.p.l.byName[a.declarer]; declarer != nil && own.listsDeviceType(declarer.ID) && s.p.of(composer).composes(ep) {
				conds[a.condition] = true
			}
		}
		if composer == s.nodeEp {
			break
		}
	}
	return conds
}

// descendantAssertionsOf: ep's asserted Descendant condition requirements,
// each with the endpoints of the declaring device type its composition
// reaches.
func (s *dtScopeConditions) descendantAssertionsOf(ep datatype.EndpointNumber) []dtDescendantAssertion {
	if !s.inScope(ep) {
		return nil
	}
	var out []dtDescendantAssertion
	for _, a := range s.assertionsOf(ep) {
		if a.req.Location != schema.LocationDescendant {
			continue
		}
		var matches []datatype.EndpointNumber
		if declarer := s.p.l.byName[a.declarer]; declarer != nil {
			for _, m := range s.p.of(ep).compositionScope() {
				if s.p.of(m).listsDeviceType(declarer.ID) {
					matches = append(matches, m)
				}
			}
		}
		out = append(out, dtDescendantAssertion{assertion: a, matches: matches})
	}
	return out
}

type dtDescendantAssertion struct {
	assertion dtAssertion
	matches   []datatype.EndpointNumber
}

// --- DeviceTypeConformance.check -------------------------------------------------------

// dtContext is what cluster requirements are judged against
// (DeviceTypeConformance.ts Context).
type dtContext struct {
	violations *[]DeviceTypeViolation
	facts      *dtResolved
	// deviceType is the device type the violation is reported for; scope
	// the one whose conditions the conformance names (the component device
	// type for a component's nested requirements).
	deviceType *schema.DeviceTypeDefinition
	scope      *schema.DeviceTypeDefinition
	conditions map[string]bool
	// unknown are the conditions the endpoint's node scope cannot answer
	// yet ([dtPass.unknownConditionsOf]).
	unknown map[string]bool
	waived  map[string]bool
	p       *dtPass
	// memoize reads the composing endpoint's components from the pass's
	// cache; the re-check under other conditions groups them afresh.
	memoize bool
}

// check is the whole judgement of one endpoint. Two device types may find the
// same fault: the first one's report is kept, and Base, judged last, adds only
// what is new (DeviceTypeConformance.check). judged is check for an endpoint in
// a node scope, and nothing for one no node endpoint is above: matter.js's
// service judges the endpoints of a node scope and leaves any other unjudged
// (packages/node/src/node/server/DeviceTypeConformanceService.ts:487-491 at
// 2fc8945be, #judge). check judges any endpoint, as DeviceTypeConformance.check
// does.
func (p *dtPass) judged(ep datatype.EndpointNumber) []DeviceTypeViolation {
	if _, ok := p.nodeEndpointOf(ep); !ok {
		return nil
	}
	return p.check(ep)
}

func (p *dtPass) check(ep datatype.EndpointNumber) []DeviceTypeViolation {
	facts := p.of(ep)
	scopeRoot, ok := p.nodeEndpointOf(ep)
	if !ok {
		scopeRoot = p.treeRootOf(ep)
	}
	collection := p.collect(scopeRoot)
	conditions := collection.conditionsOf(ep)

	violations := p.unknownStated(ep)
	judged := p.checkDeviceTypes(facts, conditions, collection, true)
	if rootAsserted := collection.rootAssertedOf(ep); len(rootAsserted) > 0 {
		// Judge again without the Root assertions and see whether it is still
		// there (DeviceTypeConformance.ts:71-85 at 2fc8945be).
		unasserted := map[string]bool{}
		for name := range conditions {
			if !rootAsserted[name] {
				unasserted[name] = true
			}
		}
		binding := map[string]bool{}
		unassertedViolations := p.checkDeviceTypes(facts, unasserted, collection, false)
		for i := range unassertedViolations {
			binding[unassertedViolations[i].Key()] = true
		}
		for i := range judged {
			if !binding[judged[i].Key()] {
				judged[i].AssertedAtRoot = true
			}
		}
	}
	violations = append(violations, judged...)
	p.checkComponentOf(&violations, facts, collection)
	p.checkDescendantCounts(&violations, collection.descendantAssertionsOf(ep))
	p.checkSingletons(&violations, facts)

	unique := make([]DeviceTypeViolation, 0, len(violations))
	seen := map[string]bool{}
	for i := range violations {
		if v := &violations[i]; !seen[v.Key()] {
			seen[v.Key()] = true
			v.Endpoint = ep
			unique = append(unique, *v)
		}
	}
	return unique
}

// checkDeviceTypes judges ep's device types and Base under conditions:
// their cluster requirements and the composition each requires.
// memoize reads the components from the pass's cache, which holds them
// under the endpoint's own conditions; a re-check under others groups
// them afresh. Mirrors DeviceTypeConformance.ts:262-288 at 2fc8945be,
// checkDeviceTypes.
func (p *dtPass) checkDeviceTypes(facts *dtResolved, conditions map[string]bool, collection *dtScopeConditions, memoize bool) []DeviceTypeViolation {
	var violations []DeviceTypeViolation
	deviceTypes := append([]*schema.DeviceTypeDefinition(nil), facts.deviceTypes...)
	if len(deviceTypes) > 0 {
		// Base, once for all device types.
		deviceTypes = append(deviceTypes, p.l.m.base...)
	}
	for _, dt := range deviceTypes {
		waived := map[string]bool{}
		if dt.Classification == schema.DeviceClassBase {
			waived = p.baseWaivers(facts)
		}
		ctx := &dtContext{violations: &violations, facts: facts, deviceType: dt, scope: dt, conditions: conditions, unknown: p.unknownConditionsOf(facts.ep), waived: waived, p: p, memoize: memoize}
		ctx.checkClusters(dt.Requirements)
		ctx.checkComposition(collection)
	}
	return violations
}

// checkClusters is used twice: for a device type's own requirements, and for
// those a component requirement nests.
func (c *dtContext) checkClusters(reqs []schema.DeviceTypeRequirement) {
	for i := range reqs {
		switch reqs[i].Element {
		case schema.RequirementServerCluster:
			c.checkCluster(&reqs[i], "server")
		case schema.RequirementClientCluster:
			c.checkCluster(&reqs[i], "client")
		default:
		}
	}
}

func (c *dtContext) checkCluster(r *schema.DeviceTypeRequirement, side string) {
	present, path, kind, ok := c.judgeCluster(r, side)
	if !ok || kind != "" || !present || side == "client" {
		return
	}
	cluster := datatype.ClusterID(r.Referent.ID)
	// The features decide what the cluster's other elements require, so a
	// cluster whose FeatureMap is not known yet is not judged inside.
	if !c.p.facts.judgeable(c.facts.ep, cluster, schema.RequirementFeature) {
		return
	}
	features := c.facts.featuresOf(cluster)
	trueNames := map[string]bool{}
	for n := range c.conditions {
		trueNames[n] = true
	}
	for _, f := range features {
		trueNames[f] = true
	}
	scope := reqScope{dt: c.scope, cluster: cluster, hasCluster: true, unknown: c.unknown}
	for i := range r.Requirements {
		nested := &r.Requirements[i]
		if !nested.Referent.Resolved || !c.p.facts.judgeable(c.facts.ep, cluster, nested.Element) {
			continue
		}
		var held bool
		switch nested.Element {
		case schema.RequirementFeature:
			held = slices.Contains(features, nested.Referent.Name)
		case schema.RequirementAttribute, schema.RequirementCommand, schema.RequirementEvent:
			held = c.p.facts.supports(c.facts.ep, cluster, nested.Element, nested.Referent.ID)
		default:
			continue
		}
		c.judge(judgement{
			req: nested, applicability: c.p.l.applicabilityOf(nested, trueNames, scope), trueNames: trueNames,
			present: held, provisional: nested.Referent.Provisional,
			path:    path + "." + nested.Referent.Name,
			subject: fmt.Sprintf("%s %s of %s", nested.Element, nested.Referent.Name, r.Referent.Name),
			cluster: cluster, hasCluster: true,
		})
	}
}

// judgeCluster judges whether the endpoint carries the cluster r names on
// side; ok is false when the cluster does not resolve.
func (c *dtContext) judgeCluster(r *schema.DeviceTypeRequirement, side string) (present bool, path string, kind ViolationKind, ok bool) {
	if !r.Referent.Resolved {
		return false, "", "", false
	}
	if side == "server" {
		present = c.facts.servers[datatype.ClusterID(r.Referent.ID)]
		path = r.Referent.Name
	} else {
		present = c.facts.clients[datatype.ClusterID(r.Referent.ID)]
		path = "client:" + r.Referent.Name
	}
	kind = c.judge(judgement{
		req: r, applicability: c.p.l.applicabilityOf(r, c.conditions, reqScope{dt: c.scope, unknown: c.unknown}), trueNames: c.conditions,
		present: present, path: path, subject: side + " cluster " + r.Referent.Name,
		cluster: datatype.ClusterID(r.Referent.ID), hasCluster: true, clusterRequirement: true,
	})
	return present, path, kind, true
}

// judgement is one requirement judged against the endpoint.
type judgement struct {
	req                *schema.DeviceTypeRequirement
	applicability      schema.Applicability
	trueNames          map[string]bool
	present            bool
	provisional        bool
	path, subject      string
	cluster            datatype.ClusterID
	hasCluster         bool
	clusterRequirement bool
}

// judge records the violation an applicability and a presence amount to
// and answers its kind ("" for none) — DeviceTypeConformance.ts judge.
func (c *dtContext) judge(j judgement) ViolationKind {
	if c.waived[j.path] {
		return ""
	}
	var kind ViolationKind
	var detail string
	switch {
	case j.applicability == schema.ApplicabilityMandatory && !j.present && !j.provisional:
		kind, detail = ViolationMissing, "Mandatory "+j.subject+" is missing"
	case j.applicability == schema.ApplicabilityNone && j.present && c.deviceType.Classification != schema.DeviceClassBase:
		// Base's requirements are duties, not restrictions.
		kind, detail = ViolationDisallowed, "Disallowed "+j.subject+" is present"
	default:
		return ""
	}
	v := DeviceTypeViolation{
		DeviceType: c.deviceType.Name, DeviceTypeID: c.deviceType.ID,
		Requirement: j.path, Kind: kind, Detail: detail,
		Conformance: j.req.Conformance.Text, Conditions: heldNames(j.req.Conformance, j.trueNames),
	}
	if j.hasCluster {
		v.Cluster, v.HasCluster = j.cluster, true
	}
	if !j.clusterRequirement {
		v.Element, v.ElementName = j.req.Element, j.req.Referent.Name
		if j.req.Element != schema.RequirementFeature {
			v.ElementID = j.req.Referent.ID
		}
	}
	*c.violations = append(*c.violations, v)
	return kind
}

// heldNames are the names a conformance references that hold: the
// conditions (and features) that made the requirement apply.
func heldNames(c schema.Conformance, trueNames map[string]bool) []string {
	var out []string
	for _, n := range c.Names() {
		if trueNames[n] {
			out = append(out, n)
		}
	}
	return out
}

// --- composition -----------------------------------------------------------------

// dtInstance is one component requirement with its applicability under the
// composing endpoint's conditions.
type dtInstance struct {
	req           *schema.DeviceTypeRequirement
	applicability schema.Applicability
}

func (i dtInstance) applies() bool {
	return i.applicability == schema.ApplicabilityMandatory || i.applicability == schema.ApplicabilityOptional
}

func (i dtInstance) tolerated() bool { return i.applicability == schema.ApplicabilityConditional }

// dtComponent collects dt's requirements for one other device type; each is an
// instance to fill.
type dtComponent struct {
	deviceType *schema.DeviceTypeDefinition
	instances  []dtInstance
	disallowed bool
}

// componentsOf: the component requirements of dt, a device type of
// composing, grouped by component device type — memoized per composing
// endpoint and device type, under the endpoint's own conditions.
func (p *dtPass) componentsOf(composing datatype.EndpointNumber, dt *schema.DeviceTypeDefinition, conditions map[string]bool) []*dtComponent {
	byDT, ok := p.components[composing]
	if !ok {
		byDT = map[*schema.DeviceTypeDefinition][]*dtComponent{}
		p.components[composing] = byDT
	}
	if found, ok := byDT[dt]; ok {
		return found
	}
	found := p.groupComponents(dt, conditions, p.unknownConditionsOf(composing))
	byDT[dt] = found
	return found
}

// groupComponents groups dt's component requirements by component device
// type under conditions, unknown left conditional
// (DeviceTypeConformance.ts groupComponents).
func (p *dtPass) groupComponents(dt *schema.DeviceTypeDefinition, conditions, unknown map[string]bool) []*dtComponent {
	var found []*dtComponent
	index := map[datatype.DeviceTypeID]*dtComponent{}
	for i := range dt.Requirements {
		r := &dt.Requirements[i]
		comp := p.l.componentOf(r)
		if comp == nil {
			continue
		}
		a := p.l.applicabilityOf(r, conditions, reqScope{dt: dt, unknown: unknown})
		entry, ok := index[comp.ID]
		if !ok {
			entry = &dtComponent{deviceType: comp, disallowed: true}
			index[comp.ID] = entry
			found = append(found, entry)
		}
		entry.instances = append(entry.instances, dtInstance{req: r, applicability: a})
		if a != schema.ApplicabilityNone {
			entry.disallowed = false
		}
	}
	return found
}

// candidatesOf goes by the exact device type; a type derived from the
// component's is not one. The composing endpoint comes first when it carries the
// component itself (listsUtility). Mirrors matter.js
// packages/model/src/logic/device-types/DeviceTypeConformance.ts:602-619 at
// 2fc8945be (candidatesOf, listsUtility).
func (p *dtPass) candidatesOf(facts *dtResolved, comp *dtComponent) []*dtResolved {
	var out []*dtResolved
	if facts.listsUtility(comp) {
		out = append(out, facts)
	}
	for _, ep := range facts.compositionScope() {
		if r := p.of(ep); r.listsDeviceType(comp.deviceType.ID) {
			out = append(out, r)
		}
	}
	return out
}

// listsUtility reports whether comp is a utility device type the endpoint lists:
// one an endpoint may have beside its application device type (Core § 9.2.1).
func (r *dtResolved) listsUtility(comp *dtComponent) bool {
	return comp.deviceType.Classification == schema.DeviceClassUtility && r.listsDeviceType(comp.deviceType.ID)
}

// failuresOf: the departures of candidate from the requirements nested in
// instance, a component requirement of the composing device type.
func (p *dtPass) failuresOf(candidate *dtResolved, instance *schema.DeviceTypeRequirement, composing *schema.DeviceTypeDefinition, collection *dtScopeConditions) []DeviceTypeViolation {
	byInstance, ok := p.failures[candidate.ep]
	if !ok {
		byInstance = map[*schema.DeviceTypeRequirement][]DeviceTypeViolation{}
		p.failures[candidate.ep] = byInstance
	}
	if v, ok := byInstance[instance]; ok {
		return v
	}
	violations := []DeviceTypeViolation{}
	ctx := &dtContext{
		violations: &violations, facts: candidate, deviceType: composing, scope: p.l.componentOf(instance),
		conditions: collection.conditionsOf(candidate.ep), unknown: p.unknownConditionsOf(candidate.ep), waived: map[string]bool{}, p: p,
	}
	ctx.checkClusters(instance.Requirements)
	byInstance[instance] = violations
	return violations
}

// checkComposition looks down from the endpoint: are the components its device
// type needs there (Core § 9.2.3)?
func (c *dtContext) checkComposition(collection *dtScopeConditions) {
	var comps []*dtComponent
	if c.memoize {
		comps = c.p.componentsOf(c.facts.ep, c.deviceType, c.conditions)
	} else {
		comps = c.p.groupComponents(c.deviceType, c.conditions, c.unknown)
	}
	candidates := map[*dtComponent][]*dtResolved{}
	for _, comp := range comps {
		found := c.p.candidatesOf(c.facts, comp)
		candidates[comp] = found
		if comp.disallowed {
			if len(found) > 0 {
				*c.violations = append(*c.violations, DeviceTypeViolation{
					DeviceType: c.deviceType.Name, DeviceTypeID: c.deviceType.ID,
					Requirement: "device:" + comp.deviceType.Name, Kind: ViolationDisallowed,
					Detail: fmt.Sprintf("The device type %s may not be a component here; endpoints with it: %d", comp.deviceType.Name, len(found)),
				})
			}
			continue
		}
		c.checkCount(comp, len(found))
		if len(found) > 0 {
			c.checkInstances(comp, found, collection)
		}
	}
	c.checkChoices(comps, candidates)
}

// checkCount reports a component with too few or too many endpoints;
// "mandatory" without a count is read as 1 or more.
func (c *dtContext) checkCount(comp *dtComponent, count int) {
	for _, inst := range comp.instances {
		var rng schema.CountRange
		switch {
		case inst.applicability == schema.ApplicabilityMandatory:
			rng = inst.req.Count
			if !rng.Set {
				rng = schema.CountRange{Set: true, Min: 1, HasMin: true}
			}
		case inst.applicability == schema.ApplicabilityOptional && count > 0:
			rng = inst.req.Count
		default:
		}
		if !rng.Set || rng.Contains(count) {
			continue
		}
		*c.violations = append(*c.violations, DeviceTypeViolation{
			DeviceType: c.deviceType.Name, DeviceTypeID: c.deviceType.ID,
			Requirement: "device:" + comp.deviceType.Name, Kind: ViolationInstanceCount,
			Detail: fmt.Sprintf("Endpoints with the component device type %s: %s required, %d present", comp.deviceType.Name, describeRange(rng), count),
		})
	}
}

// checkInstances matches the mandatory instances to distinct candidates
// that satisfy them and reports each left unmatched.
func (c *dtContext) checkInstances(comp *dtComponent, candidates []*dtResolved, collection *dtScopeConditions) {
	var mandatory []*schema.DeviceTypeRequirement
	for _, inst := range comp.instances {
		if inst.applicability == schema.ApplicabilityMandatory {
			mandatory = append(mandatory, inst.req)
		}
	}
	failures := make([][][]DeviceTypeViolation, len(mandatory))
	accepts := make([][]bool, len(mandatory))
	for i, inst := range mandatory {
		for _, cand := range candidates {
			f := c.p.failuresOf(cand, inst, c.deviceType, collection)
			failures[i] = append(failures[i], f)
			accepts[i] = append(accepts[i], len(f) == 0)
		}
	}
	matched := matchInstances(accepts)
	for i, inst := range mandatory {
		if matched[i] >= 0 {
			continue
		}
		row := failures[i]
		var reason string
		satisfiable := false
		for _, f := range row {
			if len(f) == 0 {
				satisfiable = true
			}
		}
		unoffered := commonPaths(row)
		switch {
		case satisfiable:
			reason = "the endpoints that could fill it are needed for other instances"
		case len(unoffered) > 0:
			reason = "no candidate offers " + strings.Join(unoffered, ", ")
		default:
			reason = "no candidate satisfies it"
		}
		*c.violations = append(*c.violations, DeviceTypeViolation{
			DeviceType: c.deviceType.Name, DeviceTypeID: c.deviceType.ID,
			Requirement: instancePath(comp, inst), Kind: ViolationInstanceCount,
			Detail: fmt.Sprintf("No endpoint fills %s: %s", describeInstance(comp, inst), reason),
		})
	}
}

// commonPaths: the requirement paths every candidate fails, in the first
// candidate's order.
func commonPaths(row [][]DeviceTypeViolation) []string {
	if len(row) == 0 {
		return nil
	}
	var out []string
	for i := range row[0] {
		v := &row[0][i]
		inAll := true
		for _, other := range row[1:] {
			if !slices.ContainsFunc(other, func(o DeviceTypeViolation) bool { return o.Requirement == v.Requirement }) {
				inAll = false
				break
			}
		}
		if inAll && !slices.Contains(out, v.Requirement) {
			out = append(out, v.Requirement)
		}
	}
	return out
}

// matchInstances is a bipartite matching by augmenting paths, so an endpoint
// two instances could use goes to the one with no other choice. matched[i] is
// instance i's candidate, or -1.
func matchInstances(accepts [][]bool) []int {
	owners := map[int]int{}
	var assign func(instance int, visited map[int]bool) bool
	assign = func(instance int, visited map[int]bool) bool {
		for cand := range accepts[instance] {
			if !accepts[instance][cand] || visited[cand] {
				continue
			}
			visited[cand] = true
			owner, taken := owners[cand]
			if !taken || assign(owner, visited) {
				owners[cand] = instance
				return true
			}
		}
		return false
	}
	for i := range accepts {
		assign(i, map[int]bool{})
	}
	matched := make([]int, len(accepts))
	for i := range matched {
		matched[i] = -1
	}
	for cand, inst := range owners {
		matched[inst] = cand
	}
	return matched
}

// dtChoiceMember is one alternative of a choice, with the counts it may have.
// applies false is an alternative that is allowed and not asked for.
type dtChoiceMember struct {
	applies bool
	ranges  []schema.CountRange
}

// dtChoice is the component requirements that name one choice.
type dtChoice struct {
	param   *schema.ConformanceChoice
	order   []*dtComponent
	members map[*dtComponent]*dtChoiceMember
}

// collectChoices groups the applying and tolerated component requirements
// by the choice their conformance names at its top.
func collectChoices(comps []*dtComponent) []*dtChoice {
	var order []*dtChoice
	choices := map[string]*dtChoice{}
	for _, comp := range comps {
		for _, inst := range comp.instances {
			conf := inst.req.Conformance
			if conf.Op != schema.ConfChoice || conf.Choice == nil || (!inst.applies() && !inst.tolerated()) {
				continue
			}
			ch, ok := choices[conf.Choice.Name]
			if !ok {
				ch = &dtChoice{param: conf.Choice, members: map[*dtComponent]*dtChoiceMember{}}
				choices[conf.Choice.Name] = ch
				order = append(order, ch)
			}
			ch.add(comp, inst)
		}
	}
	return order
}

// add notes inst with its component. Counts of tolerated instances are for a
// member without an applying one; add drops them when that comes and takes no
// more.
func (ch *dtChoice) add(comp *dtComponent, inst dtInstance) {
	applying := inst.applies()
	m, ok := ch.members[comp]
	switch {
	case !ok:
		ch.order = append(ch.order, comp)
		m = &dtChoiceMember{applies: applying}
		ch.members[comp] = m
	case applying && !m.applies:
		m = &dtChoiceMember{applies: true}
		ch.members[comp] = m
	case !applying && m.applies:
		return
	default:
	}
	if inst.req.Count.Set {
		m.ranges = append(m.ranges, inst.req.Count)
	}
}

// tally counts the members with endpoints in range: those that apply as
// satisfied, those only tolerated as tolerated; judged is false when no
// member applies.
func (ch *dtChoice) tally(candidates map[*dtComponent][]*dtResolved) (satisfied, tolerated int, judged bool) {
	for _, comp := range ch.order {
		m := ch.members[comp]
		judged = judged || m.applies
		count := len(candidates[comp])
		within := count > 0
		for _, r := range m.ranges {
			within = within && r.Contains(count)
		}
		switch {
		case !within:
		case m.applies:
			satisfied++
		default:
			tolerated++
		}
	}
	return satisfied, tolerated, judged
}

// checkChoices is for component requirements of the kind "one of these" (Core
// § 7.3.14); tally counts what is there. Tolerated members can help a choice
// over its count.
func (c *dtContext) checkChoices(comps []*dtComponent, candidates map[*dtComponent][]*dtResolved) {
	for _, ch := range collectChoices(comps) {
		satisfied, tolerated, judged := ch.tally(candidates)
		if !judged {
			continue
		}
		num, most := ch.param.Num, satisfied+tolerated
		var ok bool
		bound := "exactly"
		switch {
		case ch.param.OrMore:
			ok, bound = most >= num, "at least"
		case ch.param.OrLess:
			ok, bound = satisfied <= num, "at most"
		default:
			ok = satisfied <= num && most >= num
		}
		if ok {
			continue
		}
		names := make([]string, 0, len(ch.order))
		for _, comp := range ch.order {
			names = append(names, comp.deviceType.Name)
		}
		*c.violations = append(*c.violations, DeviceTypeViolation{
			DeviceType: c.deviceType.Name, DeviceTypeID: c.deviceType.ID,
			Requirement: "device:" + strings.Join(names, "|"), Kind: ViolationInstanceCount,
			Detail: fmt.Sprintf("A choice needs %s %d of the component device types %s; %d are met", bound, num, strings.Join(names, ", "), satisfied),
		})
	}
}

// dtFilling is a component requirement an endpoint fills: the composing
// device type, the component and its applying or tolerated instances.
type dtFilling struct {
	deviceType *schema.DeviceTypeDefinition
	comp       *dtComponent
	instances  []dtInstance
}

// fillingsOf: the component requirements of composer's device types that
// facts' endpoint fills with at least one applying instance. Where the
// two are one endpoint, only a utility component counts (listsUtility).
func (p *dtPass) fillingsOf(composer datatype.EndpointNumber, facts *dtResolved, conditions map[string]bool) []dtFilling {
	var filled []dtFilling
	for _, dt := range p.of(composer).deviceTypes {
		for _, comp := range p.componentsOf(composer, dt, conditions) {
			fills := facts.listsDeviceType(comp.deviceType.ID)
			if composer == facts.ep {
				fills = facts.listsUtility(comp)
			}
			if !fills {
				continue
			}
			var insts []dtInstance
			applying := false
			for _, inst := range comp.instances {
				if inst.applies() || inst.tolerated() {
					insts = append(insts, inst)
					applying = applying || inst.applies()
				}
			}
			if applying {
				filled = append(filled, dtFilling{deviceType: dt, comp: comp, instances: insts})
			}
		}
	}
	return filled
}

// unfilled is the violation of facts' endpoint filling f but satisfying none
// of its instances, or false when it satisfies one.
func (p *dtPass) unfilled(composer datatype.EndpointNumber, facts *dtResolved, f dtFilling, collection *dtScopeConditions) (DeviceTypeViolation, bool) {
	fails := make([][]DeviceTypeViolation, len(f.instances))
	for i, inst := range f.instances {
		fails[i] = p.failuresOf(facts, inst.req, f.deviceType, collection)
		if len(fails[i]) == 0 {
			return DeviceTypeViolation{}, false
		}
	}
	closest := 0
	for i := range fails {
		if len(fails[i]) < len(fails[closest]) {
			closest = i
		}
	}
	paths := make([]string, 0, len(fails[closest]))
	for i := range fails[closest] {
		paths = append(paths, fails[closest][i].Requirement)
	}
	inst := f.instances[closest].req
	role := fmt.Sprintf("component %s of %s %s", f.comp.deviceType.Name, f.deviceType.Name, p.facts.describe(composer))
	detail := fmt.Sprintf("Endpoint is %s but fails %s", role, strings.Join(paths, ", "))
	if inst.Instance != 0 {
		detail = fmt.Sprintf("The endpoint is %s, and meets no instance of that; it comes closest to instance %d, but fails %s", role, inst.Instance, strings.Join(paths, ", "))
	}
	return DeviceTypeViolation{
		DeviceType: f.deviceType.Name, DeviceTypeID: f.deviceType.ID,
		Requirement: "device:" + f.deviceType.Name + "/" + f.comp.deviceType.Name,
		Kind:        fails[closest][0].Kind, Detail: detail,
	}, true
}

// checkComponentOf looks up from the endpoint: whichever ancestor needs it as
// a component also says what it must have, and so does the endpoint itself of a
// utility component it carries. unfilled does the comparison. Mirrors matter.js
// packages/model/src/logic/device-types/DeviceTypeConformance.ts:932-996 at
// 2fc8945be (checkComponentOf).
func (p *dtPass) checkComponentOf(violations *[]DeviceTypeViolation, facts *dtResolved, collection *dtScopeConditions) {
	if len(facts.deviceTypes) == 0 {
		return
	}
	for composer, ok := facts.ep, true; ok; composer, ok = p.facts.parentOf(composer) {
		filled := p.fillingsOf(composer, facts, collection.conditionsOf(composer))
		if len(filled) > 0 && (composer == facts.ep || p.of(composer).composes(facts.ep)) {
			for _, f := range filled {
				if v, bad := p.unfilled(composer, facts, f, collection); bad {
					*violations = append(*violations, v)
				}
			}
		}
		// Further up is another node's composition.
		if p.of(composer).isNodeEndpoint() {
			break
		}
	}
}

// checkDescendantCounts covers Descendant conditions with a count, like "on
// one endpoint at least" (Core § 9.2.6).
func (p *dtPass) checkDescendantCounts(violations *[]DeviceTypeViolation, assertions []dtDescendantAssertion) {
	for _, a := range assertions {
		rng := a.assertion.req.Count
		if !rng.Set || rng.Contains(len(a.matches)) {
			continue
		}
		*violations = append(*violations, DeviceTypeViolation{
			DeviceType: a.assertion.owner, Requirement: "condition:" + a.assertion.req.Name, Kind: ViolationInstanceCount,
			Conformance: a.assertion.req.Conformance.Text,
			Detail: fmt.Sprintf("Endpoints with the condition %s: %s of %s required, %d present",
				a.assertion.req.Name, describeRange(rng), a.assertion.declarer, len(a.matches)),
		})
	}
}

func describeRange(r schema.CountRange) string {
	switch {
	case r.HasMin && r.HasMax && r.Min == r.Max:
		return fmt.Sprintf("exactly %d", r.Min)
	case r.HasMin && r.HasMax:
		return fmt.Sprintf("%d to %d", r.Min, r.Max)
	case r.HasMin:
		return fmt.Sprintf("min %d", r.Min)
	default:
		return fmt.Sprintf("max %d", r.Max)
	}
}

// instancePath: the path of one instance, always numbered.
func instancePath(comp *dtComponent, inst *schema.DeviceTypeRequirement) string {
	n := inst.Instance
	if n == 0 {
		for i, candidate := range comp.instances {
			if candidate.req == inst {
				n = i + 1
			}
		}
	}
	return fmt.Sprintf("device:%s#%d", comp.deviceType.Name, n)
}

func describeInstance(comp *dtComponent, inst *schema.DeviceTypeRequirement) string {
	subject := "component device type " + comp.deviceType.Name
	if inst.Instance == 0 {
		return subject
	}
	return fmt.Sprintf("instance %d of %s", inst.Instance, subject)
}

// --- singletons --------------------------------------------------------------------

// dtSingleton is a cluster with that quality in the node scope: which device
// type gives it and which endpoints may have it.
type dtSingleton struct {
	cluster    string
	deviceType string
	endpoints  map[datatype.EndpointNumber]bool
}

// checkSingletons finds clusters of the endpoint that belong on another one
// (Core § 7.7.3).
func (p *dtPass) checkSingletons(violations *[]DeviceTypeViolation, facts *dtResolved) {
	nodeEp, ok := p.nodeEndpointOf(facts.ep)
	if !ok {
		return
	}
	singletons, ok := p.singletons[nodeEp]
	if !ok {
		singletons = map[datatype.ClusterID]*dtSingleton{}
		for _, ep := range p.nodeScopeOf(nodeEp) {
			p.declare(singletons, ep)
		}
		p.singletons[nodeEp] = singletons
	}
	ids := make([]datatype.ClusterID, 0, len(singletons))
	for id := range singletons {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var listed map[datatype.ClusterID]bool
	for _, id := range ids {
		s := singletons[id]
		if s.endpoints[facts.ep] || !facts.servers[id] {
			continue
		}
		if listed == nil {
			listed = listedServerClusters(facts)
		}
		if listed[id] {
			continue
		}
		*violations = append(*violations, DeviceTypeViolation{
			DeviceType: s.deviceType, Requirement: s.cluster, Kind: ViolationSingletonMisplaced,
			Cluster: id, HasCluster: true,
			Detail: fmt.Sprintf("Server cluster %s is a singleton in this node, by %s; it belongs on an endpoint with that device type or with another one that lists the cluster", s.cluster, s.deviceType),
		})
	}
}

// declare adds the singletons ep's device types declare.
func (p *dtPass) declare(singletons map[datatype.ClusterID]*dtSingleton, ep datatype.EndpointNumber) {
	for _, dt := range p.of(ep).deviceTypes {
		for i := range dt.Requirements {
			r := &dt.Requirements[i]
			if r.Element != schema.RequirementServerCluster || !r.Singleton || !r.Referent.Resolved {
				continue
			}
			s, ok := singletons[datatype.ClusterID(r.Referent.ID)]
			if !ok {
				s = &dtSingleton{cluster: r.Referent.Name, deviceType: dt.Name, endpoints: map[datatype.EndpointNumber]bool{}}
				singletons[datatype.ClusterID(r.Referent.ID)] = s
			}
			s.endpoints[ep] = true
		}
	}
}

// listedServerClusters: the server clusters the endpoint's device types
// list, with any conformance.
func listedServerClusters(facts *dtResolved) map[datatype.ClusterID]bool {
	listed := map[datatype.ClusterID]bool{}
	for _, dt := range facts.deviceTypes {
		for i := range dt.Requirements {
			if r := &dt.Requirements[i]; r.Element == schema.RequirementServerCluster && r.Referent.Resolved {
				listed[datatype.ClusterID(r.Referent.ID)] = true
			}
		}
	}
	return listed
}

// baseWaivers drops Base's TagList requirement, by path, for a bridged device:
// its NodeLabel tells it from its siblings (Core § 9.2.9; Device § 11.2.6),
// which the model has no way to say.
func (p *dtPass) baseWaivers(facts *dtResolved) map[string]bool {
	parent, ok := p.facts.parentOf(facts.ep)
	if !ok || p.l.aggregator == nil || p.l.bridgedNode == nil {
		return map[string]bool{}
	}
	if !facts.listsDeviceType(p.l.bridgedNode.ID) || !p.of(parent).listsDeviceType(p.l.aggregator.ID) {
		return map[string]bool{}
	}
	return map[string]bool{"Descriptor.TAGLIST": true}
}
