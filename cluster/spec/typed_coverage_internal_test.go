// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec

import (
	"testing"

	"thingfabric.dev/go-fabric/schema"
)

// coverageFeatures is a FeatureContext over named features.
type coverageFeatures map[string]bool // defined name → supported

func (f coverageFeatures) Defined(name string) bool   { _, ok := f[name]; return ok }
func (f coverageFeatures) Supported(name string) bool { return f[name] }

// TestFeatureApplicabilityOfAnOtherwiseList walks each entry kind of an
// "otherwise" list: the first entry that applies governs the feature.
func TestFeatureApplicabilityOfAnOtherwiseList(t *testing.T) {
	t.Parallel()

	ctx := coverageFeatures{"A": true, "B": false}
	named := func(n string) schema.Conformance { return schema.Conformance{Op: schema.ConfName, Name: n} }
	otherwise := func(args ...schema.Conformance) schema.Conformance {
		return schema.Conformance{Op: schema.ConfOtherwise, Args: args}
	}
	cases := []struct {
		name string
		c    schema.Conformance
		want schema.Applicability
	}{
		{"not an otherwise list", schema.Conformance{Op: schema.ConfMandatory}, schema.ApplicabilityMandatory},
		{"a feature that holds", otherwise(named("A")), schema.ApplicabilityMandatory},
		{"a feature that does not hold, then mandatory", otherwise(named("B"), schema.Conformance{Op: schema.ConfMandatory}), schema.ApplicabilityMandatory},
		{"provisional makes a mandatory entry optional", otherwise(schema.Conformance{Op: schema.ConfProvisional}, schema.Conformance{Op: schema.ConfMandatory}), schema.ApplicabilityOptional},
		{"provisional alone governs nothing", otherwise(schema.Conformance{Op: schema.ConfProvisional}), schema.ApplicabilityNone},
		{"a trailing deprecation is skipped", otherwise(schema.Conformance{Op: schema.ConfDeprecated}), schema.ApplicabilityNone},
		{"a deprecation before another entry decides", otherwise(schema.Conformance{Op: schema.ConfDeprecated}, schema.Conformance{Op: schema.ConfMandatory}), schema.ApplicabilityNone},
		{"a revision condition is not decidable", otherwise(schema.Conformance{Op: schema.ConfRevision}), schema.ApplicabilityConditional},
		{"a described condition is not decidable", otherwise(schema.Conformance{Op: schema.ConfDesc}), schema.ApplicabilityConditional},
		{"a choice is its member", otherwise(schema.Conformance{Op: schema.ConfChoice, Args: []schema.Conformance{{Op: schema.ConfOptional}}}), schema.ApplicabilityOptional},
		{"a bracketed condition that holds", otherwise(schema.Conformance{Op: schema.ConfOptionalIf, Args: []schema.Conformance{named("A")}}), schema.ApplicabilityOptional},
		{"a bracketed condition that does not, then optional", otherwise(schema.Conformance{Op: schema.ConfOptionalIf, Args: []schema.Conformance{named("B")}}, schema.Conformance{Op: schema.ConfOptional}), schema.ApplicabilityOptional},
		{"disallowed", otherwise(schema.Conformance{Op: schema.ConfDisallowed}), schema.ApplicabilityNone},
		{"obsolete", otherwise(schema.Conformance{Op: schema.ConfObsolete}), schema.ApplicabilityNone},
		{"empty", otherwise(schema.Conformance{Op: schema.ConfEmpty}), schema.ApplicabilityOptional},
	}
	for _, c := range cases {
		if got := featureApplicability(c.c, ctx); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
