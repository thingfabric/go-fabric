// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import (
	"errors"
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Global attribute ids every server answers (Matter Core §7.13).
const (
	AttrGeneratedCommandList datatype.AttributeID = 0xFFF8
	AttrAcceptedCommandList  datatype.AttributeID = 0xFFF9
	AttrEventList            datatype.AttributeID = 0xFFFA
	AttrAttributeList        datatype.AttributeID = 0xFFFB
	AttrFeatureMap           datatype.AttributeID = 0xFFFC
	AttrClusterRevision      datatype.AttributeID = 0xFFFD
)

// The errors [CheckFeatures] reports; each wraps one of these.
var (
	// ErrUnknownFeature: a FeatureMap bit the cluster does not define.
	ErrUnknownFeature = errors.New("spec: unknown FeatureMap bits")
	// ErrFeatureWithheld: a feature the Matter version has and the module does
	// not serve ([Cluster].Withheld). It comes with ErrUnknownFeature: the
	// definition has no such bit.
	ErrFeatureWithheld = errors.New("spec: withheld feature")
	// ErrFeatureSelection: the feature selection violates a feature's
	// conformance ("O.a+" with none of its group, "X", "[LEV]" without
	// LEV, a mandatory feature left out).
	ErrFeatureSelection = errors.New("spec: illegal feature selection")
)

// featureContext answers conformance names from a definition's features
// and a FeatureMap.
type featureContext struct {
	def      *Cluster
	features uint32
}

func (f featureContext) Defined(name string) bool { return f.feature(name) != nil }

func (f featureContext) Supported(name string) bool {
	ft := f.feature(name)
	return ft != nil && f.features&ft.Mask() != 0
}

func (f featureContext) feature(name string) *Feature {
	for i := range f.def.Features {
		if f.def.Features[i].Name == name {
			return &f.def.Features[i]
		}
	}
	return nil
}

// Revision implements [schema.RevisionContext]: the definition's revision.
func (f featureContext) Revision() uint16 { return f.def.Revision }

// featuresOnly hides the revision of a context, so a revision condition
// stays conditional ([schema.RevisionContext]).
type featuresOnly struct{ schema.FeatureContext }

// Context returns the conformance context of a feature selection. It is a
// [schema.RevisionContext]: a "Rev >= vN" condition is decided against the
// definition's revision.
func Context(def *Cluster, features uint32) schema.FeatureContext {
	return featureContext{def: def, features: features}
}

// CheckFeatures checks a FeatureMap against the definition: every bit must
// be a defined feature (one the module withholds is refused with its reason,
// [ErrFeatureWithheld]), and the selection must satisfy every feature's
// conformance, as matter.js's FeatureSelectionErrors judges a selection
// (packages/model/src/logic/cluster-variance/FeatureSelectionErrors.ts).
// The combinations it refuses are those of matter.js
// packages/model/src/logic/cluster-variance/IllegalFeatureCombinations.ts.
func CheckFeatures(def *Cluster, features uint32) error {
	if extra := features &^ def.FeatureMask(); extra != 0 {
		for _, w := range def.Withheld {
			if extra&w.Mask() != 0 {
				return fmt.Errorf("%w (%w): %s %s: %s", ErrFeatureWithheld, ErrUnknownFeature, def.Name, w.Name, w.Reason)
			}
		}
		return fmt.Errorf("%w: %s 0x%X", ErrUnknownFeature, def.Name, extra)
	}
	// Conditions on ClusterRevision are left out, as in matter.js's
	// IllegalFeatureCombinations (IllegalFeatureCombinations.ts:442-443,
	// :464-468).
	ctx := featuresOnly{Context(def, features)}
	type group struct {
		choice   *schema.ConformanceChoice
		selected []string
		members  []string
	}
	groups := map[string]*group{}
	var order []string
	for fi := range def.Features {
		f := &def.Features[fi]
		selected := features&f.Mask() != 0
		switch featureApplicability(f.Conformance, ctx) {
		case schema.ApplicabilityNone:
			if selected {
				return fmt.Errorf("%w: %s feature %s is not allowed", ErrFeatureSelection, def.Name, f.Title)
			}
		case schema.ApplicabilityMandatory:
			if !selected {
				return fmt.Errorf("%w: %s feature %s is mandatory", ErrFeatureSelection, def.Name, f.Title)
			}
		default:
		}
		ch, expr, ok := choiceOf(f.Conformance)
		if !ok || expr.Applicability(ctx) == schema.ApplicabilityNone {
			continue
		}
		g := groups[ch.Name]
		if g == nil {
			g = &group{choice: ch}
			groups[ch.Name] = g
			order = append(order, ch.Name)
		}
		g.members = append(g.members, f.Title)
		if selected {
			g.selected = append(g.selected, f.Title)
		}
	}
	for _, name := range order {
		g := groups[name]
		n := len(g.selected)
		switch {
		case n < g.choice.Num && !g.choice.OrLess:
			return fmt.Errorf("%w: %s needs at least %d of %s", ErrFeatureSelection, def.Name, g.choice.Num, strings.Join(g.members, ", "))
		case n > g.choice.Num && !g.choice.OrMore:
			return fmt.Errorf("%w: %s allows at most %d of %s", ErrFeatureSelection, def.Name, g.choice.Num, strings.Join(g.members, ", "))
		}
	}
	return nil
}

// featureApplicability walks a feature's otherwise list to the first entry
// that applies, for CheckFeatures, as matter.js does for a feature selection
// (IllegalFeatureCombinations.ts:388-390, addOtherwiseRules, behind
// FeatureSelectionErrors). Applicability mirrors Conformance.ts
// computeApplicability instead, where a later mandatory term outranks an
// earlier conditional one — right for attributes, commands and events
// (ValidatedElements), wrong for features: DeviceEnergyManagement's PFR
// "[!PA].a, STA | PAU | FA | CON, O" would make PowerForecastReporting
// mandatory next to StateForecastReporting whenever STA, PAU, FA or CON is
// set, a selection matter.js accepts and chip's TC-DEM-2.6 runs (--featureSet
// 0x7C).
func featureApplicability(c schema.Conformance, ctx schema.FeatureContext) schema.Applicability {
	if c.Op != schema.ConfOtherwise {
		return c.Applicability(ctx)
	}
	provisional := false
	for i, node := range c.Args {
		if node.Op == schema.ConfProvisional {
			provisional = true
			continue
		}
		// The "D" itself decides nothing.
		if node.Op == schema.ConfDeprecated && i == len(c.Args)-1 {
			continue
		}
		applies, demands := featureEntry(node, ctx)
		if applies == schema.ApplicabilityNone {
			continue // inapplicable here; a later entry may govern
		}
		if applies == schema.ApplicabilityConditional {
			return schema.ApplicabilityConditional
		}
		if demands == schema.ApplicabilityMandatory && provisional {
			return schema.ApplicabilityOptional
		}
		return demands
	}
	return schema.ApplicabilityNone
}

// featureEntry splits one otherwise-list entry into whether it applies to
// the selection (Mandatory: yes, None: no, Conditional: not decidable from
// features) and what it demands of the feature when it does. A bracketed
// condition applies where its expression holds and makes the feature
// optional (its choice group is counted by CheckFeatures); a bare feature
// expression applies where it holds and mandates the feature; M, O, X and
// the like always apply.
func featureEntry(node schema.Conformance, ctx schema.FeatureContext) (applies, demands schema.Applicability) {
	switch node.Op {
	case schema.ConfChoice:
		return featureEntry(operand(node), ctx)
	case schema.ConfOptionalIf:
		return operand(node).Applicability(ctx), schema.ApplicabilityOptional
	case schema.ConfOptional, schema.ConfEmpty, "", schema.ConfProvisional:
		return schema.ApplicabilityMandatory, schema.ApplicabilityOptional
	case schema.ConfMandatory:
		return schema.ApplicabilityMandatory, schema.ApplicabilityMandatory
	case schema.ConfDisallowed, schema.ConfDeprecated, schema.ConfObsolete:
		return schema.ApplicabilityMandatory, schema.ApplicabilityNone
	case schema.ConfDesc, schema.ConfRevision:
		return schema.ApplicabilityConditional, schema.ApplicabilityConditional
	default:
		return node.Applicability(ctx), schema.ApplicabilityMandatory
	}
}

// choiceOf returns the choice a conformance states at its top level or in
// one of its otherwise terms ("O.a+", "[LEV].b"), with the expression it
// qualifies.
func choiceOf(c schema.Conformance) (*schema.ConformanceChoice, schema.Conformance, bool) {
	if c.Op == schema.ConfChoice && c.Choice != nil {
		return c.Choice, operand(c), true
	}
	if c.Op == schema.ConfOtherwise {
		for _, t := range c.Args {
			if ch, expr, ok := choiceOf(t); ok {
				return ch, expr, true
			}
		}
	}
	return nil, schema.Conformance{}, false
}

// operand is the operand of a unary node.
func operand(c schema.Conformance) schema.Conformance {
	if len(c.Args) == 0 {
		return schema.Conformance{Op: schema.ConfEmpty}
	}
	return c.Args[0]
}

// ResponseOf returns the response command the request command req names
// — the command of the definition whose name is req's Response and whose
// direction is [Response] — and nil for a request answered with a status
// only (Response "" or "status") or a nil req.
func (c *Cluster) ResponseOf(req *Command) *Command {
	if req == nil {
		return nil
	}
	return c.responseOf(req)
}

// responseOf returns the response command a request names, nil for a
// status-only one.
func (c *Cluster) responseOf(req *Command) *Command {
	if req.Response == "" || req.Response == "status" {
		return nil
	}
	for i := range c.Commands {
		if r := &c.Commands[i]; r.Name == req.Response && r.Direction == Response {
			return r
		}
	}
	return nil
}

// EnumSupported is specserver.Elements.EnumSupported for a conformance context.
//
// Mirrors matter.js packages/node/src/behavior/state/validation/ValueValidator.ts:165-181
// (createEnumValidator: a value is valid when it is a member's id or lies in
// a range member's constraint) and conformance-compiler.ts:856-860 at 2fc8945be
// (addEnumMemberValidation: a member's id is looked up first, then the
// range whose constraint holds the value, and that member's conformance
// decides). A member whose conformance is "D" alone stays a value the
// enum supports: matter.js compiles a bare Deprecated flag as optional
// (conformance-compiler.ts:233-240 at 2fc8945be), so ACL privilege ProxyView
// is written as connectedhomeip's TC_ACL_2_4.py step 16 expects.
func EnumSupported(e *Enum, v uint64, ctx schema.FeatureContext) bool {
	for vi := range e.Values {
		if ev := &e.Values[vi]; ev.Value == v {
			return memberSupported(ev.Conformance, ctx)
		}
	}
	for ri := range e.Ranges {
		if r := &e.Ranges[ri]; r.Contains(v) {
			return memberSupported(r.Conformance, ctx)
		}
	}
	return false
}

// memberSupported is whether an enum member of conformance c may be a
// value under ctx.
func memberSupported(c schema.Conformance, ctx schema.FeatureContext) bool {
	return c.Op == schema.ConfDeprecated || c.Applicability(ctx) != schema.ApplicabilityNone
}
