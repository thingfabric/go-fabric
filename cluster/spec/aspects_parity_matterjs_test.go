// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Parity with matter.js packages/model/test/aspects at effbe2151 — the
// runtime half of the model aspects. matter.js parses an aspect's text
// (Access, Conformance, Constraint, Quality) into its model; the module
// receives the parsed form in parity/schema.json and evaluates it in
// schema (Conformance) and cluster/spec (Access).

// TestConformanceApplicabilityParityMatterJS mirrors
// packages/model/test/aspects/ConformanceTest.ts:701-804 at effbe2151
// (describe "applicability", features AA and BB defined) and :807-827
// (describe "provisionality", isMandatory).
func TestConformanceApplicabilityParityMatterJS(t *testing.T) {
	t.Parallel()
	const (
		none = schema.ApplicabilityNone
		opt  = schema.ApplicabilityOptional
		cond = schema.ApplicabilityConditional
		mand = schema.ApplicabilityMandatory
	)
	ctx := func(supported ...string) features {
		f := features{"AA": false, "BB": false}
		for _, s := range supported {
			f[s] = true
		}
		return f
	}
	m, o, p, x, z, d := op(schema.ConfMandatory), op(schema.ConfOptional), op(schema.ConfProvisional), op(schema.ConfDisallowed), op(schema.ConfObsolete), op(schema.ConfDeprecated)
	aa, bb := name("AA"), name("BB")
	or := func(cs ...schema.Conformance) schema.Conformance { return op(schema.ConfOtherwise, cs...) }
	eq := op(schema.ConfEq, name("SomeField"), name("SomeValue"))
	for _, c := range []struct {
		it   string
		c    schema.Conformance
		f    features
		want schema.Applicability
	}{
		{"resolves plain flags: M", m, ctx(), mand},
		{"resolves plain flags: O", o, ctx(), opt},
		{"resolves plain flags: X", x, ctx(), none},
		{"resolves plain flags: Z", z, ctx(), none},
		{"resolves plain flags: D", d, ctx(), none},
		{"resolves features: AA supported", aa, ctx("AA"), mand},
		{"resolves features: AA unsupported", aa, ctx(), none},
		{"resolves features: AA, O supported", or(aa, o), ctx("AA"), mand},
		{"resolves features: AA, O unsupported", or(aa, o), ctx(), opt},
		{"makes a standalone provisional element optional", p, ctx(), opt},
		{"caps an intended mandatory conformance at optional", or(p, m), ctx(), opt},
		{"caps an intended feature conformance at optional: P, AA", or(p, aa), ctx("AA"), opt},
		{"caps an intended feature conformance at optional: P, AA & BB", or(p, op(schema.ConfAnd, aa, bb)), ctx("AA", "BB"), opt},
		{"excludes an intended feature conformance whose feature is unsupported: P, AA", or(p, aa), ctx(), none},
		{"excludes an intended feature conformance whose feature is unsupported: P, AA & BB", or(p, op(schema.ConfAnd, aa, bb)), ctx("AA"), none},
		{"leaves an intended optional conformance optional: P, O", or(p, o), ctx(), opt},
		{"leaves an intended optional conformance optional: P, [AA & BB]", or(p, op(schema.ConfOptionalIf, op(schema.ConfAnd, aa, bb))), ctx("AA", "BB"), opt},
		{"leaves an intended conditional conformance conditional", or(p, op(schema.ConfDesc)), ctx(), cond},
		{"does not cap a mandatory term preceding the provisional term", or(aa, p), ctx("AA"), mand},
		{"leaves a term that compares a value conditional: ==", eq, ctx(), cond},
		{"leaves a term that compares a value conditional: Rev", schema.Conformance{Op: schema.ConfRevision, Rev: 3}, ctx(), cond},
		{"leaves a term that compares a value conditional: == & !AA", op(schema.ConfAnd, eq, op(schema.ConfNot, aa)), ctx(), cond},
		{"leaves a term that compares a value conditional: == & AA", op(schema.ConfAnd, eq, aa), ctx("AA"), cond},
		{"leaves a term that compares a value conditional: !(==)", op(schema.ConfNot, eq), ctx(), cond},
	} {
		if got := c.c.Applicability(c.f); got != c.want {
			t.Errorf("%s: applicability %d, want %d", c.it, got, c.want)
		}
	}
	for _, c := range []struct {
		it   string
		c    schema.Conformance
		f    features
		want schema.Applicability
	}{
		{"makes a deprecated element optional", d, ctx(), opt},
		{"makes an obsolete element optional", z, ctx(), opt},
		{"decides a list ending in deprecated by the terms before it: [AA], D", or(op(schema.ConfOptionalIf, aa), d), ctx(), none},
		{"decides a list ending in deprecated by the terms before it: [AA], D supported", or(op(schema.ConfOptionalIf, aa), d), ctx("AA"), opt},
		{"decides a list ending in deprecated by the terms before it: AA, D", or(aa, d), ctx(), none},
		{"decides a list ending in deprecated by the terms before it: AA, D supported", or(aa, d), ctx("AA"), mand},
		{"decides a list ending in deprecated by the terms before it: SomeField, D", or(name("SomeField"), d), ctx(), cond},
		{"makes a deprecated term that does not end the list optional", or(d, aa), ctx(), opt},
		{"leaves a disallowed element excluded: X", x, ctx(), none},
		{"leaves a disallowed element excluded: AA, X", or(aa, x), ctx(), none},
	} {
		if got := c.c.ApplicabilityDeprecatedOptional(c.f); got != c.want {
			t.Errorf("with deprecated elements optional, %s: applicability %d, want %d", c.it, got, c.want)
		}
	}
	// provisionality: isMandatory stops at whichever of M and P comes first.
	for _, c := range []struct {
		c    schema.Conformance
		want bool
	}{
		{or(p, m), false},
		{or(d, p, m), false},
		{or(m, p), true},
	} {
		if got := c.c.IsMandatory(); got != c.want {
			t.Errorf("does not make an element optional where a mandatory term precedes the provisional one: IsMandatory = %t, want %t", got, c.want)
		}
	}
}

// TestAccessParityMatterJS mirrors
// packages/model/test/aspects/AccessTest.ts:64-84 at effbe2151 (describe
// "readable" and "writable"): R makes an element readable and W
// writable, whatever fabric and privilege flags stand beside them.
func TestAccessParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		it       string
		a        spec.Access
		readable bool
		writable bool
	}{
		{"set by R", spec.Access{RW: spec.RWRead}, true, false},
		{"set by R (R F A)", spec.Access{RW: spec.RWRead, Fabric: spec.FabricScoped, Read: datatype.PrivilegeAdminister}, true, false},
		{"set by W", spec.Access{RW: spec.RWWrite}, false, true},
		{"set by W (W F A)", spec.Access{RW: spec.RWWrite, Fabric: spec.FabricScoped, Write: datatype.PrivilegeAdminister}, false, true},
	} {
		if got := c.a.Readable(); got != c.readable {
			t.Errorf("readable %s: %t, want %t", c.it, got, c.readable)
		}
		if got := c.a.Writable(); got != c.writable {
			t.Errorf("writable %s: %t, want %t", c.it, got, c.writable)
		}
	}
}

// TestRequirementApplicabilityParityMatterJS mirrors
// packages/model/test/logic/RequirementApplicabilityTest.ts:11-47 at
// effbe2151: a requirement's conformance judged by the names that hold
// (Sit) among the names known (Sit, Lit, Cooler); a name not known is
// left conditional.
func TestRequirementApplicabilityParityMatterJS(t *testing.T) {
	t.Parallel()
	known := func(trueNames ...string) features {
		f := features{"Sit": false, "Lit": false, "Cooler": false}
		for _, n := range trueNames {
			f[n] = true
		}
		return f
	}
	or := func(cs ...schema.Conformance) schema.Conformance { return op(schema.ConfOr, cs...) }
	for _, c := range []struct {
		it   string
		c    schema.Conformance
		f    features
		want schema.Applicability
	}{
		{"makes a mandatory requirement mandatory", op(schema.ConfMandatory), known(), schema.ApplicabilityMandatory},
		{"makes a disallowed requirement inapplicable", op(schema.ConfDisallowed), known(), schema.ApplicabilityNone},
		{"applies a satisfied name", or(name("Sit"), name("Lit")), known("Sit"), schema.ApplicabilityMandatory},
		{"does not apply an unsatisfied name", or(name("Sit"), name("Lit")), known(), schema.ApplicabilityNone},
		{"leaves a name it cannot judge conditional", name("Ethernet"), features{"Sit": false}, schema.ApplicabilityConditional},
		{"leaves desc conditional", op(schema.ConfDesc), known(), schema.ApplicabilityConditional},
		{"keeps an optional fallback optional", op(schema.ConfOtherwise, name("Cooler"), op(schema.ConfOptional)), known(), schema.ApplicabilityOptional},
	} {
		if got := c.c.Applicability(c.f); got != c.want {
			t.Errorf("%s: applicability %d, want %d", c.it, got, c.want)
		}
	}
}

// TestEffectiveAccessParityMatterJS mirrors
// packages/model/test/logic/EffectiveAccessTest.ts:34-54 at effbe2151 on
// the access matter.js computes: the extractor writes each element's
// effective access into parity/schema.json and script/clustergen into the
// definition, and cluster/spec reads it. An attribute stating only "A" is
// "R A", read-only; a command stating only "O" keeps O to invoke; an
// attribute stating nothing is "RW"; a field stating only fabric access
// inherits the write of its "RW VM" attribute.
func TestEffectiveAccessParityMatterJS(t *testing.T) {
	t.Parallel()
	administered := spec.Access{RW: spec.RWRead, Read: datatype.PrivilegeAdminister}
	if administered.Writable() || administered.ReadPrivilege() != datatype.PrivilegeAdminister {
		t.Error("does not grant write to an attribute that states only a privilege")
	}
	if (spec.Access{Write: datatype.PrivilegeOperate}).WritePrivilege() != datatype.PrivilegeOperate {
		t.Error("retains the invoke privilege of a command that states only a privilege")
	}
	if !(spec.Access{RW: spec.RWReadWrite}).Writable() {
		t.Error("grants write to an attribute that states no access at all")
	}
	if !(spec.Access{RW: spec.RWReadWrite, Fabric: spec.FabricSensitive, Read: datatype.PrivilegeView, Write: datatype.PrivilegeManage}).Writable() {
		t.Error("inherits read and write into a nested value that states only fabric access")
	}
}
