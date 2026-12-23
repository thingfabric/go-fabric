// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// num, ref and op2 build a bound's expression.
func num(n float64) spec.BoundExpr { return spec.BoundExpr{Op: spec.BoundNumber, Num: n} }

func ref(name string) spec.BoundExpr { return spec.BoundExpr{Op: spec.BoundRef, Ref: name} }

func op2(op spec.BoundOp, l, r spec.BoundExpr) spec.BoundExpr {
	return spec.BoundExpr{Op: op, Args: []spec.BoundExpr{l, r}}
}

// TestBoundExpressionParity: a bound the generator keeps as an expression
// tree is computed against the sibling attributes, one row per kind of
// expression the snapshot states (W3-clugen-01). The vectors follow
// matter.js packages/model/test/aspects/ConstraintTest.ts at effbe2151
// ("2^10", "min maxOf(holdTimeMin, 10)", "0 to segmentDuration / 2",
// "max (2^62) - 1") over Constraint.ts:969-1096 (evaluate): a name that
// does not resolve leaves the bound without a number, which admits.
func TestBoundExpressionParity(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{Name: "T", Attributes: []spec.Attribute{
		{ID: 1, Name: "NumberOfPositions"},
		{ID: 2, Name: "HoldTimeMin"},
		{ID: 3, Name: "SegmentDuration"},
		{ID: 4, Name: "PanMax"},
		{ID: 5, Name: "PanMin"},
		{ID: 6, Name: "Unserved"},
		{ID: 7, Name: "Limits"},
	}}
	inst := &Elements{def: def}
	type limits struct{ Max int16 }
	peers := func(id datatype.AttributeID) (any, bool) {
		switch id {
		case 1:
			return uint8(3), true
		case 2:
			return uint16(25), true
		case 3:
			return uint32(9), true
		case 4:
			return int16(180), true
		case 5:
			return int16(-180), true
		case 7:
			return limits{Max: 40}, true
		}
		return nil, false
	}
	for _, c := range []struct {
		name string
		expr spec.BoundExpr
		want float64
		ok   bool
	}{
		{"reference - literal", op2(spec.BoundSub, ref("numberOfPositions"), num(1)), 2, true},
		{"reference + literal", op2(spec.BoundAdd, ref("holdTimeMin"), num(1)), 26, true},
		{"reference - reference", op2(spec.BoundSub, ref("panMax"), ref("panMin")), 360, true},
		{"literal * expression", op2(spec.BoundMul, num(-1), op2(spec.BoundSub, ref("panMax"), ref("panMin"))), -360, true},
		{"literal - reference", op2(spec.BoundSub, num(1500), ref("holdTimeMin")), 1475, true},
		{"reference / literal", op2(spec.BoundDiv, ref("segmentDuration"), num(2)), 4.5, true},
		{"power", op2(spec.BoundPow, num(2), num(10)), 1024, true},
		{"negative power is -(|a|^b)", op2(spec.BoundPow, num(-2), num(62)), -(1 << 62), true},
		{"power - literal", op2(spec.BoundSub, op2(spec.BoundPow, num(2), num(62)), num(1)), 1<<62 - 1, true},
		{"maxOf reference and literal", op2(spec.BoundMax, ref("holdTimeMin"), num(10)), 25, true},
		{"maxOf skips what does not resolve", op2(spec.BoundMax, ref("unserved"), num(10)), 10, true},
		{"minOf + literal", op2(spec.BoundAdd, op2(spec.BoundMin, ref("panMax"), ref("holdTimeMin")), num(1)), 26, true},
		{"dotted reference", ref("limits.max"), 40, true},
		{"unresolved operand", op2(spec.BoundSub, ref("unserved"), num(1)), 0, false},
		{"maxOf without a number", spec.BoundExpr{Op: spec.BoundMax, Args: []spec.BoundExpr{ref("unserved")}}, 0, false},
		{"unscaled unit", spec.BoundExpr{Op: spec.BoundUnresolved}, 0, false},
		{"operator without its operands", spec.BoundExpr{Op: spec.BoundSub, Args: []spec.BoundExpr{num(1)}}, 0, false},
		{"unknown operator", spec.BoundExpr{Op: 99, Args: []spec.BoundExpr{num(1), num(2)}}, 0, false},
	} {
		got, ok := inst.bound(&spec.Bound{Expr: &c.expr}, peers)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s: bound = %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}

	// The constraint holds or fails on the computed bound; a bound naming
	// what does not resolve admits ("max numberOfPositions - 1").
	less1 := op2(spec.BoundSub, ref("numberOfPositions"), num(1))
	c := spec.Constraint{Text: "max numberOfPositions - 1", Max: &spec.Bound{Expr: &less1}}
	if !inst.satisfies(c, 2, peers) || inst.satisfies(c, 3, peers) {
		t.Error("max numberOfPositions - 1 against 3 positions: want 2 admitted, 3 refused")
	}
	if !inst.satisfies(c, 3, nil) {
		t.Error("an unresolved bound refused")
	}
	// Literal bounds hold without peers ("-2^62 to 2^62").
	low, high := op2(spec.BoundPow, num(-2), num(62)), op2(spec.BoundPow, num(2), num(62))
	r := spec.Constraint{Text: "-2^62 to 2^62", Min: &spec.Bound{Expr: &low}, Max: &spec.Bound{Expr: &high}}
	if !inst.satisfies(r, 1<<62, nil) || inst.satisfies(r, 1<<63, nil) || inst.satisfies(r, -(1<<63), nil) {
		t.Error("-2^62 to 2^62: want 2^62 admitted, ±2^63 refused")
	}
}
