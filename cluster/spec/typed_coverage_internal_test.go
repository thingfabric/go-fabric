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
	named := func(n string) Conformance { return Conformance{Op: schema.ConfName, Name: n} }
	otherwise := func(args ...Conformance) Conformance { return Conformance{Op: schema.ConfOtherwise, Args: args} }
	cases := []struct {
		name string
		c    Conformance
		want Applicability
	}{
		{"not an otherwise list", Conformance{Op: schema.ConfMandatory}, ApplicabilityMandatory},
		{"a feature that holds", otherwise(named("A")), ApplicabilityMandatory},
		{"a feature that does not hold, then mandatory", otherwise(named("B"), Conformance{Op: schema.ConfMandatory}), ApplicabilityMandatory},
		{"provisional makes a mandatory entry optional", otherwise(Conformance{Op: schema.ConfProvisional}, Conformance{Op: schema.ConfMandatory}), ApplicabilityOptional},
		{"provisional alone governs nothing", otherwise(Conformance{Op: schema.ConfProvisional}), ApplicabilityNone},
		{"a trailing deprecation is skipped", otherwise(Conformance{Op: schema.ConfDeprecated}), ApplicabilityNone},
		{"a deprecation before another entry decides", otherwise(Conformance{Op: schema.ConfDeprecated}, Conformance{Op: schema.ConfMandatory}), ApplicabilityNone},
		{"a revision condition is not decidable", otherwise(Conformance{Op: schema.ConfRevision}), ApplicabilityConditional},
		{"a described condition is not decidable", otherwise(Conformance{Op: schema.ConfDesc}), ApplicabilityConditional},
		{"a choice is its member", otherwise(Conformance{Op: schema.ConfChoice, Args: []Conformance{{Op: schema.ConfOptional}}}), ApplicabilityOptional},
		{"a bracketed condition that holds", otherwise(Conformance{Op: schema.ConfOptionalIf, Args: []Conformance{named("A")}}), ApplicabilityOptional},
		{"a bracketed condition that does not, then optional", otherwise(Conformance{Op: schema.ConfOptionalIf, Args: []Conformance{named("B")}}, Conformance{Op: schema.ConfOptional}), ApplicabilityOptional},
		{"disallowed", otherwise(Conformance{Op: schema.ConfDisallowed}), ApplicabilityNone},
		{"obsolete", otherwise(Conformance{Op: schema.ConfObsolete}), ApplicabilityNone},
		{"empty", otherwise(Conformance{Op: schema.ConfEmpty}), ApplicabilityOptional},
	}
	for _, c := range cases {
		if got := featureApplicability(c.c, ctx); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
