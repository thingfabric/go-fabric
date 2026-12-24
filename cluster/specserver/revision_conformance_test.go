// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// TestRevisionConditionResolvesAgainstTheDefinition: "Rev >= vN" is
// decided against the definition's revision, as matter.js's runtime
// conformance compiler decides it (ConformantNode or NonconformantNode,
// conformance-compiler.ts:252-254 at effbe2151): an element "Rev >= v7" or
// "Rev >= v7, O" is mandatory on a v7 definition; on a v6 one the first is
// refused and the second optional. "[Rev >= v7]" is optional on v7 and not
// applicable on v6. A feature selection is not judged on the revision
// (`Conformance.Special.Revision`, IllegalFeatureCombinations.ts:443-444;
// `Conformance.Special.OptionalIf`, IllegalFeatureCombinations.ts:464-469).
func TestRevisionConditionResolvesAgainstTheDefinition(t *testing.T) {
	t.Parallel()
	rev7 := schema.Conformance{Op: schema.ConfRevision, Rev: 7}
	cases := []struct {
		name     string
		c        schema.Conformance
		revision uint16
		want     schema.Applicability
	}{
		{"Rev >= v7 on v7", rev7, 7, schema.ApplicabilityMandatory},
		{"Rev >= v7 on v8", rev7, 8, schema.ApplicabilityMandatory},
		{"Rev >= v7 on v6", rev7, 6, schema.ApplicabilityNone},
		{"Rev >= v7, O on v7", op(schema.ConfOtherwise, rev7, op(schema.ConfOptional)), 7, schema.ApplicabilityMandatory},
		{"Rev >= v7, O on v6", op(schema.ConfOtherwise, rev7, op(schema.ConfOptional)), 6, schema.ApplicabilityOptional},
		{"[Rev >= v7] on v7", op(schema.ConfOptionalIf, rev7), 7, schema.ApplicabilityOptional},
		{"[Rev >= v7] on v6", op(schema.ConfOptionalIf, rev7), 6, schema.ApplicabilityNone},
		{"Rev >= v1 on unset revision", schema.Conformance{Op: schema.ConfRevision, Rev: 1}, 0, schema.ApplicabilityMandatory},
	}
	for _, tc := range cases {
		def := &spec.Cluster{Name: "Synthetic", Revision: tc.revision}
		if got := tc.c.Applicability(spec.Context(def, 0)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		// Without a revision the condition stays conditional
		// (Conformance.ts computeApplicability).
		if got := tc.c.Applicability(features{}); tc.c.Op == schema.ConfRevision && got != schema.ApplicabilityConditional {
			t.Errorf("%s without a revision: %v", tc.name, got)
		}
	}

	attr := func(c schema.Conformance) spec.Attribute {
		return spec.Attribute{ID: 2, Name: "MinLevel", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}, Conformance: c}
	}
	for _, tc := range []struct {
		name     string
		c        schema.Conformance
		revision uint16
		declared bool
		served   bool
		refused  bool
	}{
		{"Rev >= v7, O on v7", op(schema.ConfOtherwise, rev7, op(schema.ConfOptional)), 7, false, true, false},
		{"Rev >= v7, O on v6", op(schema.ConfOtherwise, rev7, op(schema.ConfOptional)), 6, false, false, false},
		{"Rev >= v7, O on v6 declared", op(schema.ConfOtherwise, rev7, op(schema.ConfOptional)), 6, true, true, false},
		{"Rev >= v7 on v6 declared", rev7, 6, true, false, true},
	} {
		def := &spec.Cluster{ID: 0xFFF1_FC01, Name: "Synthetic", Revision: tc.revision, Attributes: []spec.Attribute{attr(tc.c)}}
		var opts specserver.Selection
		if tc.declared {
			opts.Attributes = []datatype.AttributeID{2}
		}
		inst, err := specserver.NewElements(def, opts)
		if (err != nil) != tc.refused {
			t.Errorf("%s: err %v", tc.name, err)
			continue
		}
		if err == nil && inst.Serves(2) != tc.served {
			t.Errorf("%s: served %v, want %v", tc.name, inst.Serves(2), tc.served)
		}
	}

	// A feature whose conformance is "[Rev >= v7]" stays selectable — and
	// unselected — below the revision.
	def := &spec.Cluster{Name: "Synthetic", Revision: 6, Features: []spec.Feature{
		{Name: "FT", Title: "Feature", Bit: 0, Conformance: op(schema.ConfOptionalIf, rev7)},
	}}
	for _, sel := range []uint32{0, 1} {
		if err := spec.CheckFeatures(def, sel); err != nil {
			t.Errorf("feature [Rev >= v7] on v6, selection %d: %v", sel, err)
		}
	}
}
