// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/model/src/aspects/Conformance.ts (matter.js) — the order of its steps is the behaviour, held by TestConformanceApplicabilityParityMatterJS.

package schema

import "slices"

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

// Conformance is a conformance expression, a tree: the condition under
// which a cluster element, a field or a device type's requirement is
// mandatory, optional or disallowed. The generated cluster definitions
// (cluster/spec) and the device-type tables of this package state it in this
// one type. The zero value states nothing and counts as optional.
type Conformance struct {
	// Text is the expression as matter.js prints it; set on the root only.
	Text string
	Op   ConformanceOp
	// Name is the referenced name of a [ConfName] node: a feature, a
	// condition, another element or a field.
	Name string
	// Value is the JSON text of a [ConfValue] node.
	Value string
	// Rev is the revision of a [ConfRevision] node ("Rev >= v4").
	Rev int
	// Choice is the parameter of a [ConfChoice] node ("O.a+").
	Choice *ConformanceChoice
	// Args are the operands: the terms of an otherwise list, [lhs, rhs] of a
	// binary operator, the operand of "!", an optionalIf or a choice.
	Args []Conformance
}

// ConformanceChoice is the parameter of a choice node: the group, how many
// of its members to pick, and whether more or fewer may be.
type ConformanceChoice struct {
	Name   string
	Num    int
	OrMore bool
	OrLess bool
}

// Applicability is matter.js's Conformance.Applicability.
type Applicability uint8

// Applicability values.
const (
	// ApplicabilityNone: the element may not appear.
	ApplicabilityNone Applicability = iota
	// Optional: the implementation decides.
	ApplicabilityOptional
	// ApplicabilityConditional: features alone do not decide — another element, a
	// field value or the revision does.
	ApplicabilityConditional
	// ApplicabilityMandatory: the element must appear.
	ApplicabilityMandatory
)

// FeatureContext answers which names are features of the cluster
// (defined) and which of those the server supports.
type FeatureContext interface {
	Defined(name string) bool
	Supported(name string) bool
}

// RevisionContext is a [FeatureContext] that also knows the revision of
// the cluster it judges ([Context] returns one). A revision condition
// ("Rev >= vN") is decided against it: present at or above revision N,
// absent below — matter.js's runtime conformance compiler decides the
// node when it compiles the schema, whose revision defaults to 1
// (packages/node/src/behavior/state/validation/conformance-compiler.ts:251-255
// at effbe2151). A context without a revision leaves
// the condition conditional, as matter.js's model-level
// computeApplicability does (packages/model/src/aspects/Conformance.ts:995-997,
// :1005-1007 at effbe2151).
type RevisionContext interface {
	FeatureContext
	Revision() uint16
}

// revisionApplicability decides a ConfRevision node: Mandatory where the
// context's revision reaches c.Rev, None below it, Conditional without a
// revision.
func revisionApplicability(c Conformance, ctx FeatureContext) Applicability {
	rc, ok := ctx.(RevisionContext)
	if !ok {
		return ApplicabilityConditional
	}
	rev := int(rc.Revision())
	if rev == 0 {
		rev = 1 // conformance-compiler.ts:254, `?? 1`
	}
	if rev >= c.Rev {
		return ApplicabilityMandatory
	}
	return ApplicabilityNone
}

// IsMandatory mirrors Conformance.isMandatory: "M", or an otherwise list
// that reaches "M" before any "P". It decides whether a payload field is
// mandatory (ValueModel.mandatory, which TlvOfModel encodes as TlvField).
func (c Conformance) IsMandatory() bool {
	switch c.Op {
	case ConfMandatory:
		return true
	case ConfOtherwise:
		for _, t := range c.Args {
			switch t.Op {
			case ConfProvisional:
				return false
			case ConfMandatory:
				return true
			default:
			}
		}
	default:
	}
	return false
}

// IsDisallowed reports a bare "X".
func (c Conformance) IsDisallowed() bool { return c.Op == ConfDisallowed }

// Applicability is what the expression makes of its element for a server; a
// term that deprecates or retires the element disallows it. With the
// functions below it is a port of matter.js
// packages/model/src/aspects/Conformance.ts (applicabilityFor,
// computeApplicability).
func (c Conformance) Applicability(ctx FeatureContext) Applicability {
	return c.applicability(ctx, false)
}

// ApplicabilityDeprecatedOptional is [Conformance.Applicability] with the
// terms that deprecate or retire an element optional — applicabilityFor's
// deprecatedIsOptional (packages/model/src/aspects/Conformance.ts:182,
// :985-987 at effbe2151), which a client judges an element the peer
// implements by.
func (c Conformance) ApplicabilityDeprecatedOptional(ctx FeatureContext) Applicability {
	return c.applicability(ctx, true)
}

func (c Conformance) applicability(ctx FeatureContext, deprecatedIsOptional bool) Applicability {
	if c.Op == ConfOtherwise {
		fallback := ApplicabilityNone
		provisional := false
		for i, node := range c.Args {
			if node.Op == ConfProvisional {
				provisional = true
				continue
			}
			// The "D" itself decides nothing.
			if node.Op == ConfDeprecated && i == len(c.Args)-1 {
				continue
			}
			switch assessOuter(node, ctx, deprecatedIsOptional) {
			case ApplicabilityConditional:
				fallback = ApplicabilityConditional
			case ApplicabilityOptional:
				if fallback != ApplicabilityConditional {
					fallback = ApplicabilityOptional
				}
			case ApplicabilityMandatory:
				if provisional {
					return ApplicabilityOptional
				}
				return ApplicabilityMandatory
			default:
			}
		}
		return fallback
	}
	return assessOuter(c, ctx, deprecatedIsOptional)
}

func assessOuter(c Conformance, ctx FeatureContext, deprecatedIsOptional bool) Applicability {
	switch c.Op {
	case ConfChoice:
		// Choice conformance is ignored for these purposes.
		return assessOuter(arg(c), ctx, deprecatedIsOptional)
	case ConfOptional, ConfEmpty, "":
		return ApplicabilityOptional
	case ConfOptionalIf:
		if a := assessInner(arg(c), ctx); a != ApplicabilityMandatory {
			return a
		}
		return ApplicabilityOptional
	case ConfDisallowed:
		return ApplicabilityNone
	case ConfDeprecated, ConfObsolete:
		if deprecatedIsOptional {
			return ApplicabilityOptional
		}
		return ApplicabilityNone
	case ConfProvisional:
		return ApplicabilityOptional
	case ConfMandatory:
		return ApplicabilityMandatory
	case ConfDesc:
		return ApplicabilityConditional
	case ConfRevision:
		return revisionApplicability(c, ctx)
	default:
		return assessInner(c, ctx)
	}
}

func assessInner(c Conformance, ctx FeatureContext) Applicability {
	switch c.Op {
	case ConfName:
		if ctx.Defined(c.Name) {
			if ctx.Supported(c.Name) {
				return ApplicabilityMandatory
			}
			return ApplicabilityNone
		}
		// A field or element name: indeterminate here.
		return ApplicabilityConditional
	case ConfNot:
		switch assessInner(arg(c), ctx) {
		case ApplicabilityNone:
			return ApplicabilityMandatory
		case ApplicabilityMandatory:
			return ApplicabilityNone
		default:
			return ApplicabilityConditional
		}
	case ConfAnd:
		lhs, rhs := assessInner(lhsOf(c), ctx), assessInner(rhsOf(c), ctx)
		switch {
		case lhs == ApplicabilityNone || rhs == ApplicabilityNone:
			return ApplicabilityNone
		case lhs == ApplicabilityConditional || rhs == ApplicabilityConditional:
			return ApplicabilityConditional
		}
		return ApplicabilityMandatory
	case ConfRevision:
		return revisionApplicability(c, ctx)
	case ConfOr:
		lhs, rhs := assessInner(lhsOf(c), ctx), assessInner(rhsOf(c), ctx)
		switch {
		case lhs == ApplicabilityNone && rhs == ApplicabilityNone:
			return ApplicabilityNone
		case lhs == ApplicabilityMandatory || rhs == ApplicabilityMandatory:
			return ApplicabilityMandatory
		}
		return ApplicabilityConditional
	default:
		// Member access, comparisons, XOR and values depend on the values of
		// the record.
		return ApplicabilityConditional
	}
}

// arg, lhsOf and rhsOf are the operands of a node; a missing one is empty.
func arg(c Conformance) Conformance {
	if len(c.Args) == 0 {
		return Conformance{Op: ConfEmpty}
	}
	return c.Args[0]
}

func lhsOf(c Conformance) Conformance { return arg(c) }

func rhsOf(c Conformance) Conformance {
	if len(c.Args) < 2 {
		return Conformance{Op: ConfEmpty}
	}
	return c.Args[1]
}

// Names returns the names an expression references — conditions, features
// and elements — in the order they appear, each once. A chain of "." over
// plain names is one name ("RootNode.GroupcastListenerCond"). It answers what
// matter.js's collectNames does
// (packages/model/src/logic/device-types/ModelLookups.ts:234-276 at effbe2151).
func (c Conformance) Names() []string { return c.appendNames(nil) }

func (c Conformance) appendNames(names []string) []string {
	if name := c.qualifiedName(); name != "" {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
		return names
	}
	for n := range c.Args {
		names = c.Args[n].appendNames(names)
	}
	return names
}

// qualifiedName is the name c spells, "" when it is neither a name nor a
// chain of names (matter.js collectDotSegments,
// packages/model/src/aspects/Conformance.ts:845 at effbe2151).
func (c Conformance) qualifiedName() string {
	switch c.Op {
	case ConfName:
		return c.Name
	case ConfDot:
		if l, r := lhsOf(c).qualifiedName(), rhsOf(c).qualifiedName(); l != "" && r != "" {
			return l + "." + r
		}
	default:
	}
	return ""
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
