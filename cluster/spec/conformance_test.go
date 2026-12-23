// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"
)

// features is a FeatureContext over named features.
type features map[string]bool // defined name → supported

func (f features) Defined(name string) bool   { _, ok := f[name]; return ok }
func (f features) Supported(name string) bool { return f[name] }

func name(n string) schema.Conformance { return schema.Conformance{Op: schema.ConfName, Name: n} }

func op(o schema.ConformanceOp, args ...schema.Conformance) schema.Conformance {
	return schema.Conformance{Op: o, Args: args}
}

// TestApplicability mirrors matter.js's computeApplicability
// (packages/model/src/aspects/Conformance.ts) case by case.
func TestApplicability(t *testing.T) {
	t.Parallel()
	ctx := features{"A": true, "B": false}
	const (
		none = schema.ApplicabilityNone
		opt  = schema.ApplicabilityOptional
		cond = schema.ApplicabilityConditional
		mand = schema.ApplicabilityMandatory
	)
	cases := []struct {
		name string
		c    schema.Conformance
		want schema.Applicability
	}{
		{"empty", schema.Conformance{}, opt},
		{"M", op(schema.ConfMandatory), mand},
		{"O", op(schema.ConfOptional), opt},
		{"P", op(schema.ConfProvisional), opt},
		{"X", op(schema.ConfDisallowed), none},
		{"D", op(schema.ConfDeprecated), none},
		{"Z", op(schema.ConfObsolete), none},
		{"desc", op(schema.ConfDesc), cond},
		{"Rev >= v2 without a revision", schema.Conformance{Op: schema.ConfRevision, Rev: 2}, cond},
		{"supported feature", name("A"), mand},
		{"unsupported feature", name("B"), none},
		{"element name", name("Other"), cond},
		{"[A]", op(schema.ConfOptionalIf, name("A")), opt},
		{"[B]", op(schema.ConfOptionalIf, name("B")), none},
		{"[Other]", op(schema.ConfOptionalIf, name("Other")), cond},
		{"!A", op(schema.ConfNot, name("A")), none},
		{"!B", op(schema.ConfNot, name("B")), mand},
		{"!Other", op(schema.ConfNot, name("Other")), cond},
		{"A & B", op(schema.ConfAnd, name("A"), name("B")), none},
		{"A & Other", op(schema.ConfAnd, name("A"), name("Other")), cond},
		{"A & A", op(schema.ConfAnd, name("A"), name("A")), mand},
		{"A | B", op(schema.ConfOr, name("A"), name("B")), mand},
		{"B | B", op(schema.ConfOr, name("B"), name("B")), none},
		{"B | Other", op(schema.ConfOr, name("B"), name("Other")), cond},
		{"A ^ B", op(schema.ConfXor, name("A"), name("B")), cond},
		{"Status == Success", op(schema.ConfEq, name("Status"), name("Success")), cond},
		{"O.a+", schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1, OrMore: true}, Args: []schema.Conformance{op(schema.ConfOptional)}}, opt},
		{"choice without expression", schema.Conformance{Op: schema.ConfChoice, Choice: &schema.ConformanceChoice{Name: "a", Num: 1}}, opt},
		{"A, [B]", op(schema.ConfOtherwise, name("A"), op(schema.ConfOptionalIf, name("B"))), mand},
		{"B, [A]", op(schema.ConfOtherwise, name("B"), op(schema.ConfOptionalIf, name("A"))), opt},
		{"B, Other", op(schema.ConfOtherwise, name("B"), name("Other")), cond},
		{"Other, O", op(schema.ConfOtherwise, name("Other"), op(schema.ConfOptional)), cond},
		{"B, X", op(schema.ConfOtherwise, name("B"), op(schema.ConfDisallowed)), none},
		{"P, M", op(schema.ConfOtherwise, op(schema.ConfProvisional), op(schema.ConfMandatory)), opt},
		{"A, D", op(schema.ConfOtherwise, op(schema.ConfOptional), op(schema.ConfDeprecated)), opt},
		{"binary without operands", op(schema.ConfAnd), cond},
	}
	for _, tc := range cases {
		if got := tc.c.Applicability(ctx); got != tc.want {
			t.Errorf("%s: applicability %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestIsMandatory mirrors Conformance.isMandatory.
func TestIsMandatory(t *testing.T) {
	t.Parallel()
	cases := []struct {
		c    schema.Conformance
		want bool
	}{
		{op(schema.ConfMandatory), true},
		{op(schema.ConfOptional), false},
		{op(schema.ConfOtherwise, op(schema.ConfOptionalIf, name("Status")), op(schema.ConfMandatory)), true},
		{op(schema.ConfOtherwise, op(schema.ConfProvisional), op(schema.ConfMandatory)), false},
		{op(schema.ConfOtherwise, name("A")), false},
	}
	for i, tc := range cases {
		if got := tc.c.IsMandatory(); got != tc.want {
			t.Errorf("case %d: IsMandatory = %t", i, got)
		}
	}
	if !op(schema.ConfDisallowed).IsDisallowed() || op(schema.ConfMandatory).IsDisallowed() {
		t.Error("IsDisallowed")
	}
	f := spec.Field{Conformance: op(schema.ConfMandatory)}
	if !f.Mandatory() {
		t.Error("Field.Mandatory")
	}
}

// TestApplicabilityDeprecatedOptional: applicabilityFor's
// deprecatedIsOptional (packages/model/src/aspects/Conformance.ts:985-987
// at effbe2151) makes a deprecated or obsolete term optional; a disallowed
// one stays out, and a trailing "D" still leaves the terms before it to
// decide (:937-939).
func TestApplicabilityDeprecatedOptional(t *testing.T) {
	t.Parallel()
	ctx := features{"US": false}
	for _, c := range []struct {
		name string
		c    schema.Conformance
		want schema.Applicability
	}{
		{"D", op(schema.ConfDeprecated), schema.ApplicabilityOptional},
		{"Z", op(schema.ConfObsolete), schema.ApplicabilityOptional},
		{"X", op(schema.ConfDisallowed), schema.ApplicabilityNone},
		{"[US], D", op(schema.ConfOtherwise, op(schema.ConfOptionalIf, name("US")), op(schema.ConfDeprecated)), schema.ApplicabilityNone},
	} {
		if got := c.c.ApplicabilityDeprecatedOptional(ctx); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
