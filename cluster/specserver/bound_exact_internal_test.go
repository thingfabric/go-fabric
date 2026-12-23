// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"math"
	"math/big"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// TestBoundExactArithmetic holds the exact bound an integer value is
// compared against ([Elements.boundExact], [Elements.evalBoundExact],
// exactOp, ratOf) to each of its operators and operand kinds: "-", "*" and
// "/" exactly, a division by zero without a number, a power exact for a
// whole exponent and computed as float64 otherwise (an infinity without a
// number), maxOf / minOf over the numeric arguments only, a sibling of any
// integer width exactly, a float sibling as the value it holds, and NaN, a
// string and an opaque node without a number (review II, wave 1's exact
// integer bounds).
func TestBoundExactArithmetic(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{Name: "T", Attributes: []spec.Attribute{
		{ID: 1, Name: "Big"},
		{ID: 2, Name: "Half"},
		{ID: 3, Name: "NotANumber"},
		{ID: 4, Name: "Text"},
		{ID: 5, Name: "Unserved"},
	}}
	inst := &Elements{def: def}
	peers := func(id datatype.AttributeID) (any, bool) {
		switch id {
		case 1:
			return uint64(math.MaxUint64), true
		case 2:
			return 1.5, true
		case 3:
			return math.NaN(), true
		case 4:
			return "x", true
		}
		return nil, false
	}
	op := func(o spec.BoundOp, args ...spec.BoundExpr) *spec.Bound {
		return &spec.Bound{Expr: &spec.BoundExpr{Op: o, Args: args}}
	}
	rat := func(s string) *big.Rat {
		r, ok := new(big.Rat).SetString(s)
		if !ok {
			t.Fatalf("bad rational %q", s)
		}
		return r
	}
	for _, c := range []struct {
		name  string
		bound *spec.Bound
		want  *big.Rat // nil: no number
	}{
		{"no bound", nil, nil},
		{"integer bound", &spec.Bound{Int: -5}, rat("-5")},
		{"uint64 sibling beyond int64", &spec.Bound{Ref: "big"}, rat("18446744073709551615")},
		{"float sibling", &spec.Bound{Ref: "half"}, rat("3/2")},
		{"NaN sibling", &spec.Bound{Ref: "notANumber"}, nil},
		{"string sibling", &spec.Bound{Ref: "text"}, nil},
		{"difference", op(spec.BoundSub, num(7), num(2)), rat("5")},
		{"product", op(spec.BoundMul, num(3), ref("big")), rat("55340232221128654845")},
		{"quotient", op(spec.BoundDiv, num(7), num(2)), rat("7/2")},
		{"division by zero", op(spec.BoundDiv, num(7), num(0)), nil},
		{"negative base", op(spec.BoundPow, num(-2), num(3)), rat("-8")},
		{"negative exponent as float64", op(spec.BoundPow, num(2), num(-1)), rat("1/2")},
		{"fractional exponent as float64", op(spec.BoundPow, num(4), num(0.5)), rat("2")},
		{"float64 power beyond range", op(spec.BoundPow, num(10), num(400)), nil},
		{"unresolved operand", op(spec.BoundAdd, ref("unserved"), num(1)), nil},
		{"maxOf skips what does not resolve", op(spec.BoundMax, ref("unserved"), num(1), num(3)), rat("3")},
		{"minOf", op(spec.BoundMin, num(3), num(1), num(2)), rat("1")},
		{"minOf without a number", op(spec.BoundMin, ref("unserved")), nil},
		{"unscaled unit", op(spec.BoundUnresolved), nil},
		{"NaN literal", &spec.Bound{Expr: &spec.BoundExpr{Op: spec.BoundNumber, Num: math.NaN()}}, nil},
	} {
		got, ok := inst.boundExact(c.bound, peers)
		switch {
		case c.want == nil && ok:
			t.Errorf("%s: boundExact = %v, want no number", c.name, got)
		case c.want != nil && (!ok || got.Cmp(c.want) != 0):
			t.Errorf("%s: boundExact = %v, %v; want %v", c.name, got, ok, c.want)
		}
	}
}
