// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package surface

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// ErrUnknownLevel is returned by [Policies.Validate] for a level
// [schema.Levels] does not list.
var ErrUnknownLevel = errors.New("surface: unknown specification level")

// ErrLevelAboveVersion is returned by [Policies.Validate] for a level above
// the newest patch of [Policies].Version: a level limits a version, it
// never extends it. A host that passes an operator's string gets it for
// "1.7" at version "1.6".
var ErrLevelAboveVersion = errors.New("surface: specification level above the Matter version")

// ErrWithheld is wrapped by the [*WithheldError] a composition returns
// when the specification level or the Matter version does not have the device's
// type or a cluster the type mandates, or when the device selects a feature the
// module withholds in its version ([ReasonWithheldAtVersion]): the device is
// not composed, its report is
// (an operator's setting withholds, it never fails the node).
var ErrWithheld = errors.New("surface: device withheld by the specification level")

// WithheldError names the endpoint a level withheld and the elements the
// level does not know: the device type, the mandated clusters.
type WithheldError struct {
	Endpoint string
	Elements []Element
	// Report is the endpoint's report: the policies' digest, the
	// decisions so far and the withheld elements; the effective surface
	// is empty.
	Report Report
}

// Error names the endpoint, the level and each element.
func (e *WithheldError) Error() string {
	parts := make([]string, 0, len(e.Elements))
	var held []string
	for _, el := range e.Elements {
		if i := slices.IndexFunc(e.Report.Decisions, func(d Decision) bool {
			return d.Element == el && d.Reason.Code == ReasonWithheldAtVersion
		}); i >= 0 {
			held = append(held, el.String()+": "+e.Report.Decisions[i].Reason.Detail)
			continue
		}
		parts = append(parts, el.String())
	}
	if len(held) > 0 && len(parts) == 0 {
		return fmt.Sprintf("surface: device withheld by the Matter version: endpoint %q: %s does not serve %s", e.Endpoint, e.Report.Version, strings.Join(held, ", "))
	}
	parts = append(parts, held...)
	level := ""
	if e.Report.Level != "" {
		level = " " + string(e.Report.Level)
	}
	return fmt.Sprintf("%s: endpoint %q: level%s does not know %s", ErrWithheld, e.Endpoint, level, strings.Join(parts, ", "))
}

// Unwrap returns [ErrWithheld].
func (e *WithheldError) Unwrap() error { return ErrWithheld }

// newestLevel is the newest patch of p's version, the level that limits
// nothing; "" for a version that does not resolve.
func (p Policies) newestLevel() schema.Level {
	if v, err := p.Version.Profile(); err == nil {
		return v.Level()
	}
	return ""
}

// EffectiveLevel is the level p composes at: [Policies].Level when it is
// set, else the level the selected [Policies].Profiles agree on, else the
// newest patch of [Policies].Version ([Policies.LevelOrigin] names which);
// "" when there is none, for policies [Policies.Validate] refuses.
func (p Policies) EffectiveLevel() schema.Level {
	if p.Level != "" {
		return p.Level
	}
	if l, _, ok := p.profileLevel(); ok && l != "" {
		return l
	}
	return p.newestLevel()
}

// Validate rejects policies without a version ([ErrNoVersion]) or with one
// the module does not serve ([ErrUnsupportedVersion]); then a level,
// [Policies].Level or a selected profile's, above the version's newest
// patch ([ErrLevelAboveVersion]) or one [schema.Levels] does not list
// ([ErrUnknownLevel]); then a profile name the register does not list
// ([ErrUnknownProfile]), and two selected profiles with different levels
// when Level is "" ([ErrProfileLevelConflict]). device.New and node.New
// call it first.
func (p Policies) Validate() error {
	v, err := p.Version.Profile()
	if err != nil {
		return err
	}
	if err := checkLevel(p.Level, v); err != nil {
		return err
	}
	return p.validateProfiles(v)
}

// checkLevel rejects a level the version v cannot be limited to; "" sets
// none.
func checkLevel(l schema.Level, v *schema.VersionProfile) error {
	if l == "" || l == v.Level() {
		return nil
	}
	var names []string
	known := false
	for _, k := range schema.Levels() {
		if !above(k, v.Level()) {
			names = append(names, string(k))
			known = known || k == l
		}
	}
	if known {
		return nil
	}
	list := strings.Join(names, ", ")
	if above(l, v.Level()) {
		return fmt.Errorf("%w: %q (version %s is served at %s; levels: %s)", ErrLevelAboveVersion, l, v.Line(), v.Level(), list)
	}
	return fmt.Errorf("%w: %q (levels: %s)", ErrUnknownLevel, l, list)
}

// above reports whether a parses as a dotted revision above b.
func above(a, b schema.Level) bool {
	x, okA := dotted(a)
	y, okB := dotted(b)
	return okA && okB && slices.Compare(x, y) > 0
}

func dotted(l schema.Level) ([]int, bool) {
	parts := strings.Split(string(l), ".")
	out := make([]int, len(parts))
	for i, s := range parts {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// levelPolicyName is the built-in level policy's name in a [Decision].
const levelPolicyName = "level"

// configurationVersion is BridgedDeviceBasicInformation (0x0039)'s
// ConfigurationVersion (cluster/spec/bridgeddevicebasicinformation
// AttrConfigurationVersion, 0x0018).
const (
	bdbiCluster          datatype.ClusterID = 0x0039
	configurationVersion uint32             = 0x0018
)

// absentReason is the level policy's reason for an element the level
// does not know; the chain rewrites it for a mandatory element to
// [ReasonMandatoryAtPin].
func absentReason(l schema.Level) Reason { return Reason{Code: ReasonAbsentAtLevel, Detail: string(l)} }

// withheldReason is the reason of the keep decision on an element that
// withholds its endpoint.
func withheldReason(l schema.Level) Reason { return Reason{Code: ReasonWithheld, Detail: string(l)} }

// clusterKey is one cluster of one endpoint.
type clusterKey struct {
	endpoint string
	cluster  datatype.ClusterID
}

// levelPolicy is the built-in policy that composes at a specification
// level: it removes the optional surface the level does not know, keeps
// what the pin mandates, and withholds an endpoint whose device type or
// mandated cluster the level does not know — never the root (Endpoint
// ""), which keeps such an element as mandatory at the pin. [Policies.chain] builds it
// over the candidates, so it judges each cluster's features as a set.
type levelPolicy struct {
	// defs are the definitions of the policies' version.
	defs  *spec.Definitions
	level schema.Level
	// unlimited: the level is the version's newest patch; the policy keeps
	// everything silently.
	unlimited bool
	// readd are the features re-added so the selection stays valid at
	// the pin (rule 4).
	readd map[Element]bool
	// withheld are the elements that withhold their endpoint, in
	// candidate order.
	withheld []Element
}

func (*levelPolicy) Name() string { return levelPolicyName }

// newLevelPolicy precomputes the level's set decisions over candidates;
// unlimited says the level is the version's newest patch.
func newLevelPolicy(defs *spec.Definitions, level schema.Level, unlimited bool, candidates []Element) *levelPolicy {
	p := &levelPolicy{defs: defs, level: level, unlimited: unlimited, readd: map[Element]bool{}}
	if p.unlimited {
		return p
	}
	var order []clusterKey
	features := map[clusterKey][]Element{}
	clusters := map[clusterKey]Element{}
	for _, el := range candidates {
		k := clusterKey{el.Endpoint, el.Cluster}
		switch el.Kind {
		case KindDeviceType:
			if el.Endpoint != "" && el.Levels != 0 && !el.Levels.Has(level) {
				p.withheld = append(p.withheld, el)
			}
		case KindCluster:
			clusters[k] = el
			if el.Endpoint != "" && el.Mandatory && el.Levels != 0 && !el.Levels.Has(level) {
				p.withheld = append(p.withheld, el)
			}
		case KindFeature:
			if _, ok := features[k]; !ok {
				order = append(order, k)
			}
			features[k] = append(features[k], el)
		default:
		}
	}
	for _, k := range order {
		p.checkFeatureSet(k, features[k], clusters)
	}
	return p
}

// checkFeatureSet re-adds removed features of one cluster, smallest bit
// first, until the remaining selection passes spec.CheckFeatures (rule
// 4); when none does, the cluster withholds its endpoint.
func (p *levelPolicy) checkFeatureSet(k clusterKey, feats []Element, clusters map[clusterKey]Element) {
	def := p.defs.Cluster(k.cluster)
	if def == nil {
		return
	}
	var selection uint32
	var removed []Element
	for _, f := range feats {
		selection |= f.ID
		if !f.Mandatory && f.Levels != 0 && !f.Levels.Has(p.level) {
			removed = append(removed, f)
		}
	}
	if len(removed) == 0 {
		return
	}
	slices.SortFunc(removed, func(a, b Element) int { return int(int64(a.ID) - int64(b.ID)) })
	remaining := selection
	for _, f := range removed {
		remaining &^= f.ID
	}
	for _, f := range removed {
		if spec.CheckFeatures(def, remaining) == nil {
			return
		}
		remaining |= f.ID
		p.readd[f] = true
	}
	if spec.CheckFeatures(def, remaining) == nil || k.endpoint == "" {
		// The root is never withheld: every feature is back.
		return
	}
	el, ok := clusters[k]
	if !ok {
		// No cluster candidate came with the features: the withheld
		// element is made up, with the provenance of the first feature
		// that states one, so the report that names it marshals.
		el = Element{Endpoint: k.endpoint, Cluster: k.cluster, Kind: KindCluster, ID: uint32(k.cluster), Provenance: ProvenanceKitDefault}
		for _, f := range feats {
			if f.Provenance != 0 {
				el.Provenance = f.Provenance
				break
			}
		}
	}
	if !slices.Contains(p.withheld, el) {
		p.withheld = append(p.withheld, el)
	}
}

// Judge answers from the precomputed sets: a known element is kept
// silently; an unknown one that withholds its endpoint is kept with the
// withheld reason, a re-added feature and ConfigurationVersion with
// theirs, and any other is removed (the chain keeps a mandatory one).
func (p *levelPolicy) Judge(el Element) (v Verdict, reason Reason) {
	if p.unlimited || el.Levels == 0 || el.Levels.Has(p.level) {
		return Keep, Reason{}
	}
	if slices.Contains(p.withheld, el) {
		return Keep, withheldReason(p.level)
	}
	switch {
	case el.Kind == KindAttribute && el.Cluster == bdbiCluster && el.ID == configurationVersion:
		return Keep, Reason{Code: ReasonSurfaceChangeSignal}
	case el.Kind == KindFeature && p.readd[el]:
		return Keep, Reason{Code: ReasonFeatureSetInvalid}
	default:
		return Remove, absentReason(p.level)
	}
}

// ServerInternal returns the level policy's keep decisions on the
// elements of the effective endpoint ep that the level of p does not know
// and no element of decided names: what a hand-written server or the
// endpoint assembler chose itself ([ReasonServerInternal]) — and on
// BridgedDeviceBasicInformation's ConfigurationVersion, which the
// assembler mounts on every bridged endpoint, the rule that keeps it at
// every level ([ReasonSurfaceChangeSignal]). It returns none at the
// version's newest patch. A feature is its one-bit mask. A command id's levels are those
// of the directions the endpoint serves it in: a request's where the id
// is accepted, a response's where it is generated, both where it is both
// — the level table keys a command id by its direction.
func (p Policies) ServerInternal(ep Endpoint, decided []Element) []Decision {
	level := p.EffectiveLevel()
	if level == p.newestLevel() {
		return nil
	}
	type key struct {
		cluster datatype.ClusterID
		kind    Kind
		id      uint32
	}
	known := map[key]bool{}
	for _, el := range decided {
		known[key{el.Cluster, el.Kind, el.ID}] = true
	}
	var out []Decision
	add := func(cluster datatype.ClusterID, kind Kind, id uint32, levels schema.LevelSet) {
		if levels == 0 || levels.Has(level) || known[key{cluster, kind, id}] {
			return
		}
		known[key{cluster, kind, id}] = true
		el := Element{Endpoint: ep.Key, Cluster: cluster, Kind: kind, ID: id, Provenance: ProvenanceKitDefault, Levels: levels}
		reason := Reason{Code: ReasonServerInternal}
		if kind == KindAttribute && cluster == bdbiCluster && id == configurationVersion {
			reason = Reason{Code: ReasonSurfaceChangeSignal}
		}
		out = append(out, Decision{Element: el, Policy: levelPolicyName, Verdict: Keep, Reason: reason})
	}
	for _, c := range ep.Clusters {
		cid := c.ID
		add(cid, KindCluster, uint32(cid), schema.ClusterLevels(cid))
		for x := c.FeatureMap; x != 0; x &= x - 1 {
			b := bits.TrailingZeros32(x)
			add(cid, KindFeature, uint32(1)<<b, schema.ClusterFeatureLevels(cid, uint8(b))) //nolint:gosec // G115: a bit index below 32
		}
		for _, id := range sortedIDs(c.Attributes) {
			add(cid, KindAttribute, uint32(id), schema.ClusterAttributeLevels(cid, id))
		}
		for _, id := range sortedIDs(append(slices.Clone(c.Accepted), c.Generated...)) {
			var levels schema.LevelSet
			if slices.Contains(c.Accepted, id) {
				levels |= schema.ClusterRequestCommandLevels(cid, id)
			}
			if slices.Contains(c.Generated, id) {
				levels |= schema.ClusterResponseCommandLevels(cid, id)
			}
			add(cid, KindCommand, uint32(id), levels)
		}
		for _, id := range sortedIDs(c.Events) {
			add(cid, KindEvent, uint32(id), schema.ClusterEventLevels(cid, id))
		}
	}
	return out
}

func sortedIDs[T ~uint32](ids []T) []T {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

// ElementLevels returns the levels the element exists at, from the
// generated table ([schema.ClusterLevels] and its siblings): what the
// device layer and the node fill [Element].Levels with.
func ElementLevels(el Element) schema.LevelSet {
	switch el.Kind {
	case KindDeviceType:
		return schema.DeviceTypeLevels(datatype.DeviceTypeID(el.ID)) //nolint:gosec // G115: a device type id is 16-bit
	case KindCluster:
		return schema.ClusterLevels(datatype.ClusterID(el.ID))
	case KindFeature:
		if el.ID == 0 {
			return 0
		}
		return schema.ClusterFeatureLevels(el.Cluster, uint8(bits.TrailingZeros32(el.ID))) //nolint:gosec // G115: a bit index below 32
	case KindAttribute:
		return schema.ClusterAttributeLevels(el.Cluster, datatype.AttributeID(el.ID))
	case KindCommand:
		// A command candidate is a request: the device layer declares its
		// commands from the accepted ones (specserver.Selection.Commands, read as
		// spec.Request — device/surface.go conformanceOf).
		return schema.ClusterRequestCommandLevels(el.Cluster, datatype.CommandID(el.ID))
	case KindEvent:
		return schema.ClusterEventLevels(el.Cluster, datatype.EventID(el.ID))
	default:
		return 0
	}
}
