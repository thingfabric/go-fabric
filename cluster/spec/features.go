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

// Revision implements [RevisionContext]: the definition's revision.
func (f featureContext) Revision() uint16 { return f.def.Revision }

// featuresOnly hides the revision of a context, so a revision condition
// stays conditional ([RevisionContext]).
type featuresOnly struct{ FeatureContext }

// Context returns the conformance context of a feature selection. It is a
// [RevisionContext]: a "Rev >= vN" condition is decided against the
// definition's revision.
func Context(def *Cluster, features uint32) FeatureContext {
	return featureContext{def: def, features: features}
}

// CheckFeatures checks a FeatureMap against the definition: every bit must
// be a defined feature, and the selection must satisfy every feature's
// conformance, as matter.js's FeatureSelectionErrors judges a selection
// (packages/model/src/logic/cluster-variance/FeatureSelectionErrors.ts).
// This file ports parts of matter.js
// packages/model/src/logic/cluster-variance/IllegalFeatureCombinations.ts.
func CheckFeatures(def *Cluster, features uint32) error {
	if extra := features &^ def.FeatureMask(); extra != 0 {
		return fmt.Errorf("%w: %s 0x%X", ErrUnknownFeature, def.Name, extra)
	}
	// A feature selection is judged on features alone: matter.js's
	// IllegalFeatureCombinations lets a revision condition gate nothing
	// ("Revision gates presence on the cluster revision rather than on
	// features", IllegalFeatureCombinations.ts:441-443; an optionalIf on a
	// revision disallows nothing, :464-468).
	ctx := featuresOnly{Context(def, features)}
	type group struct {
		choice   *Choice
		selected []string
		members  []string
	}
	groups := map[string]*group{}
	var order []string
	for fi := range def.Features {
		f := &def.Features[fi]
		selected := features&f.Mask() != 0
		switch featureApplicability(f.Conformance, ctx) {
		case ApplicabilityNone:
			if selected {
				return fmt.Errorf("%w: %s feature %s is not allowed", ErrFeatureSelection, def.Name, f.Title)
			}
		case ApplicabilityMandatory:
			if !selected {
				return fmt.Errorf("%w: %s feature %s is mandatory", ErrFeatureSelection, def.Name, f.Title)
			}
		default:
		}
		ch, expr, ok := f.Conformance.choiceOf()
		if !ok || expr.Applicability(ctx) == ApplicabilityNone {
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

// featureApplicability judges one feature's conformance for CheckFeatures
// the way matter.js judges a feature selection: in an otherwise list "the
// first applicable entry governs, so an entry's rules hold only where every
// earlier entry is inapplicable" (IllegalFeatureCombinations.ts
// addOtherwiseRules :388-390, behind FeatureSelectionErrors). Applicability
// mirrors Conformance.ts computeApplicability instead, where a later
// mandatory term outranks an earlier conditional one — right for
// attributes, commands and events (ValidatedElements), wrong for features:
// DeviceEnergyManagement's PFR "[!PA].a, STA | PAU | FA | CON, O" would
// make PowerForecastReporting mandatory next to StateForecastReporting
// whenever STA, PAU, FA or CON is set, a selection matter.js accepts and
// chip's TC-DEM-2.6 runs (--featureSet 0x7C).
func featureApplicability(c Conformance, ctx FeatureContext) Applicability {
	if c.Op != schema.ConfOtherwise {
		return assessOuter(c, ctx, false)
	}
	provisional := false
	for i, node := range c.Args {
		if node.Op == schema.ConfProvisional {
			provisional = true
			continue
		}
		// A trailing "D" announces a future deprecation; the terms before
		// it decide.
		if node.Op == schema.ConfDeprecated && i == len(c.Args)-1 {
			continue
		}
		applies, demands := featureEntry(node, ctx)
		if applies == ApplicabilityNone {
			continue // inapplicable here; a later entry may govern
		}
		if applies == ApplicabilityConditional {
			return ApplicabilityConditional
		}
		if demands == ApplicabilityMandatory && provisional {
			return ApplicabilityOptional
		}
		return demands
	}
	// Where no entry governs the feature is not applicable at all.
	return ApplicabilityNone
}

// featureEntry splits one otherwise-list entry into whether it applies to
// the selection (Mandatory: yes, None: no, Conditional: not decidable from
// features) and what it demands of the feature when it does. A bracketed
// condition applies where its expression holds and makes the feature
// optional (its choice group is counted by CheckFeatures); a bare feature
// expression applies where it holds and mandates the feature; M, O, X and
// the like always apply.
func featureEntry(node Conformance, ctx FeatureContext) (applies, demands Applicability) {
	switch node.Op {
	case schema.ConfChoice:
		return featureEntry(arg(node), ctx)
	case schema.ConfOptionalIf:
		return assessInner(arg(node), ctx), ApplicabilityOptional
	case schema.ConfOptional, schema.ConfEmpty, "", schema.ConfProvisional:
		return ApplicabilityMandatory, ApplicabilityOptional
	case schema.ConfMandatory:
		return ApplicabilityMandatory, ApplicabilityMandatory
	case schema.ConfDisallowed, schema.ConfDeprecated, schema.ConfObsolete:
		return ApplicabilityMandatory, ApplicabilityNone
	case schema.ConfDesc, schema.ConfRevision:
		return ApplicabilityConditional, ApplicabilityConditional
	default:
		return assessInner(node, ctx), ApplicabilityMandatory
	}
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
// a range member's constraint) and conformance-compiler.ts:856-860 at effbe2151
// (addEnumMemberValidation: a member's id is looked up first, then the
// range whose constraint holds the value, and that member's conformance
// decides). A member whose conformance is "D" alone stays a value the
// enum supports: matter.js compiles a bare Deprecated flag as optional
// (conformance-compiler.ts:233-240 at effbe2151), so ACL privilege ProxyView
// is written as connectedhomeip's TC_ACL_2_4.py step 16 expects.
func EnumSupported(e *Enum, v uint64, ctx FeatureContext) bool {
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
func memberSupported(c Conformance, ctx FeatureContext) bool {
	return c.Op == schema.ConfDeprecated || c.Applicability(ctx) != ApplicabilityNone
}
