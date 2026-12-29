// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	cddef "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// Parity with matter.js
// packages/node/test/behavior/state/validation/constraintTest.ts at
// 2fc8945be, a part of its table groups. Not here: the plain bounds and
// "max with reference (sibling keyed by id)", the compound constraints, and
// the groups over named enum values, bitmaps, durations, a struct, and the
// entries of a list of bitmaps, structs or durations or after a null entry.
// matter.js
// validates a record whose "test" field carries the constraint and whose
// siblings it names; here "Test" is an attribute of a synthetic cluster,
// its siblings attributes the Siblings resolve, and the bound is the form
// script/clustergen gives it — a literal, a reference, or a
// spec.BoundExpr tree.

// constraintCluster is a cluster with the attribute Test of type t and
// constraint c beside the given sibling attributes, every one a nullable
// uint16 unless the sibling states its type.
func constraintCluster(t spec.Type, c spec.Constraint, siblings ...spec.Attribute) *spec.Cluster {
	def := &spec.Cluster{ID: 0xFFF1_FC02, Name: "Test", Revision: 1, Attributes: []spec.Attribute{
		rw(0, "Test", t, spec.Quality{}, c),
	}}
	return withSiblings(def, siblings...)
}

func withSiblings(def *spec.Cluster, siblings ...spec.Attribute) *spec.Cluster {
	for n := range siblings {
		s := siblings[n]
		s.ID = datatype.AttributeID(n + 1)
		if s.Type.Kind == 0 {
			s.Type = spec.Type{Kind: spec.KindUint, Bits: 16}
		}
		s.Conformance, s.Access, s.Quality.Nullable = op(schema.ConfMandatory), spec.Access{RW: spec.RWRead}, true
		def.Attributes = append(def.Attributes, s)
	}
	return def
}

// record is the sibling values a case's record holds, by attribute id; a
// missing id is a missing reference.
type record map[datatype.AttributeID]any

func (r record) peers(id datatype.AttributeID) (any, bool) { v, ok := r[id]; return v, ok }

var uint16Type = spec.Type{Kind: spec.KindUint, Bits: 16}

// ref is a reference node of matter.js's Constraint.Expression tree.
func ref(name string) spec.BoundExpr { return spec.BoundExpr{Op: spec.BoundRef, Ref: name} }

// plus is ref(name) + n.
func plus(name string, n float64) *spec.BoundExpr {
	return &spec.BoundExpr{Op: spec.BoundAdd, Args: []spec.BoundExpr{ref(name), {Op: spec.BoundNumber, Num: n}}}
}

func TestConstraintParityMatterJS(t *testing.T) {
	t.Parallel()
	type check struct {
		name  string
		value any
		rec   record
		ok    bool
	}
	run := func(t *testing.T, def *spec.Cluster, constraint string, checks []check) {
		t.Helper()
		inst := mustInstance(t, def, 0)
		for _, c := range checks {
			_, err := inst.ValidateWrite(0, c.value, c.rec.peers)
			switch {
			case c.ok && err != nil:
				t.Errorf("%s: refused: %v", c.name, err)
			case !c.ok && statusOf(err) != contract.StatusConstraintError:
				t.Errorf("%s: err = %v, want CONSTRAINT_ERROR", c.name, err)
			case !c.ok && !strings.Contains(err.Error(), constraint):
				t.Errorf("%s: %q does not name %q", c.name, err, constraint)
			}
		}
	}

	// state/validation/constraintTest.ts:26-36: percent100ths "0.01% to 100.00%",
	// which the generator writes in the encoded unit (1 to 10000) as it does
	// ClosureDimension's Resolution.
	t.Run("percentage bound", func(t *testing.T) {
		t.Parallel()
		resolution := cddef.Definition(versiontest.Profile()).Attribute(cddef.AttrResolution)
		if resolution == nil || resolution.Constraint.Min == nil || resolution.Constraint.Min.Int != 1 || resolution.Constraint.Max.Int != 10000 {
			t.Fatalf("generated percent bound %+v", resolution)
		}
		c := spec.Constraint{Text: "0.01% to 100.00%", Min: &spec.Bound{Int: 1}, Max: &spec.Bound{Int: 10000}}
		run(t, constraintCluster(spec.Type{Name: "percent100ths", Kind: spec.KindUint, Bits: 16}, c), c.Text, []check{
			{"accepts a value within the encoded range", uint64(5000), nil, true},
			{"rejects a value above the encoded range", uint64(10001), nil, false},
		})
	})

	// state/validation/constraintTest.ts:38-55: the entry constraint of a list of
	// percent100ths.
	t.Run("percentage bound of a list entry", func(t *testing.T) {
		t.Parallel()
		entry := spec.Constraint{Text: "0% to 100%", Min: &spec.Bound{Int: 0}, Max: &spec.Bound{Int: 10000}}
		c := spec.Constraint{Text: "max 4[0% to 100%]", Max: &spec.Bound{Int: 4}, Entry: &entry}
		list := spec.Type{Kind: spec.KindList, Entry: &spec.Field{Name: "entry", Type: spec.Type{Name: "percent100ths", Kind: spec.KindUint, Bits: 16}}}
		run(t, constraintCluster(list, c), "Test[0]", []check{
			{"accepts an entry within the encoded range", []uint16{5000}, nil, true},
			{"rejects an entry above the encoded range", []uint16{10001}, nil, false},
		})
	})

	// state/validation/constraintTest.ts:57-69: "min MinVal", MinVal nullable.
	t.Run("min with reference", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "min minVal", Min: &spec.Bound{Ref: "minVal"}}
		run(t, constraintCluster(uint16Type, c, spec.Attribute{Name: "MinVal"}), c.Text, []check{
			{"accepts if over", uint64(5), record{1: uint16(4)}, true},
			{"rejects if under", uint64(3), record{1: uint16(4)}, false},
			{"accepts if reference value is missing", uint64(3), record{}, true},
			{"accepts if reference value is null", uint64(3), record{1: nil}, true},
		})
	})

	// state/validation/constraintTest.ts:71-83: "min (MinVal + 1)".
	t.Run("min with expression", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "min minVal + 1", Min: &spec.Bound{Expr: plus("minVal", 1)}}
		run(t, constraintCluster(uint16Type, c, spec.Attribute{Name: "MinVal"}), c.Text, []check{
			{"accepts if over", uint64(6), record{1: uint16(4)}, true},
			{"rejects if under", uint64(4), record{1: uint16(4)}, false},
			{"accepts if reference value is missing", uint64(3), record{}, true},
			{"accepts if reference value is null", uint64(3), record{1: nil}, true},
		})
	})

	// "max with reference" (state/validation/constraintTest.ts:99-111): "max MaxVal".
	t.Run("max with reference", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "max maxVal", Max: &spec.Bound{Ref: "maxVal"}}
		run(t, constraintCluster(uint16Type, c, spec.Attribute{Name: "MaxVal"}), c.Text, []check{
			{"rejects if over", uint64(5), record{1: uint16(4)}, false},
			{"accepts if under", uint64(3), record{1: uint16(4)}, true},
			{"accepts if reference value is missing", uint64(3), record{}, true},
			{"accepts if reference value is null", uint64(3), record{1: nil}, true},
		})
	})

	// "range with expression" (state/validation/constraintTest.ts:182-194): "0 to NumberOfPositions-1".
	t.Run("range with expression", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "0 to numberOfPositions - 1", Min: &spec.Bound{Int: 0}, Max: &spec.Bound{Expr: plus("numberOfPositions", -1)}}
		run(t, constraintCluster(uint16Type, c, spec.Attribute{Name: "NumberOfPositions"}), c.Text, []check{
			{"accepts if under", uint64(1), record{1: uint16(2)}, true},
			{"rejects if over", uint64(2), record{1: uint16(2)}, false},
		})
	})

	// state/validation/constraintTest.ts:198-259: "Limits.HoldTimeMin to Limits.HoldTimeMax", the dotted
	// reference the generator keeps as a qualified Ref.
	t.Run("range with dot-qualified reference", func(t *testing.T) {
		t.Parallel()
		type limits struct{ HoldTimeMin, HoldTimeMax *uint16 }
		u16 := func(v uint16) *uint16 { return &v }
		both := record{1: limits{HoldTimeMin: u16(10), HoldTimeMax: u16(100)}}
		c := spec.Constraint{Text: "limits.holdTimeMin to limits.holdTimeMax", Min: &spec.Bound{Ref: "limits.holdTimeMin"}, Max: &spec.Bound{Ref: "limits.holdTimeMax"}}
		def := constraintCluster(uint16Type, c, spec.Attribute{Name: "Limits", Type: spec.Type{Kind: spec.KindStruct}})
		run(t, def, c.Text, []check{
			{"accepts at the lower bound", uint64(10), both, true},
			{"accepts within the bounds", uint64(50), both, true},
			{"accepts at the upper bound", uint64(100), both, true},
			{"rejects below the lower bound", uint64(9), both, false},
			{"rejects zero", uint64(0), both, false},
			{"rejects above the upper bound", uint64(101), both, false},
			{"rejects the far end of the type range", uint64(65535), both, false},
			{"accepts if the referenced element is missing", uint64(65535), record{}, true},
			{"accepts if the referenced member is missing", uint64(65535), record{1: limits{HoldTimeMin: u16(10)}}, true},
		})
	})

	// state/validation/constraintTest.ts:540-562 at 2fc8945be: "max 2" bounds the length in UTF-8 bytes
	// (matter.js #4995), so "éa", two characters, is three bytes and over.
	t.Run("string length", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "max 2", Max: &spec.Bound{Int: 2}}
		run(t, constraintCluster(spec.Type{Kind: spec.KindString}, c), c.Text, []check{
			{"accepts if under", "ab", nil, true},
			{"rejects if over", "abc", nil, false},
			{"rejects if over in UTF-8 bytes", "éa", nil, false},
		})
	})

	// state/validation/constraintTest.ts:564-568 at 2fc8945be: "min 3" is reached by "éa" in bytes.
	t.Run("string minimum length", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "min 3", Min: &spec.Bound{Int: 3}}
		run(t, constraintCluster(spec.Type{Kind: spec.KindString}, c), c.Text, []check{
			{"accepts multi-byte characters that reach the minimum in bytes", "éa", nil, true},
		})
	})

	// state/validation/constraintTest.ts:570-584 at 2fc8945be: "max 8{1}", one codepoint at most; the length
	// stays in bytes ("𩸽" is four), the codepoints a second bound.
	t.Run("string length with codepoints", func(t *testing.T) {
		t.Parallel()
		c := spec.Constraint{Text: "max 8{1}", Max: &spec.Bound{Int: 8}, CpMax: 1}
		run(t, constraintCluster(spec.Type{Kind: spec.KindString}, c), c.Text, []check{
			{"accepts if under", "𩸽", nil, true},
			{"rejects if over", "𩸽定", nil, false},
		})
	})
}
