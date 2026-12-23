// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"fmt"
	"math"
	"math/big"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// arithmetic is one way to compute a bound: with float64, for a float, a
// length and a count ([Elements.satisfies]), or exactly, for an integer
// value ([Elements.satisfiesInt]), where 2^62 - 1 stays 2^62 - 1.
type arithmetic[T any] struct {
	// number is a Go value of the model as a T; false for no number.
	number func(v any) (T, bool)
	// apply computes one of the operators of two operands.
	apply func(op spec.BoundOp, l, r T) (T, bool)
	less  func(a, b T) bool
}

var (
	floating = arithmetic[float64]{
		number: asFloat,
		apply:  applyFloat,
		less:   func(a, b float64) bool { return a < b },
	}
	exact = arithmetic[*big.Rat]{
		number: ratOf,
		apply:  applyExact,
		less:   func(a, b *big.Rat) bool { return a.Cmp(b) < 0 },
	}
)

// bound is the number b computes beside the sibling attributes; false for
// no bound and for one without a number.
func (i *Elements) bound(b *spec.Bound, peers Siblings) (float64, bool) {
	return boundOf(i, b, peers, floating)
}

// boundExact is [Elements.bound] computed exactly.
func (i *Elements) boundExact(b *spec.Bound, peers Siblings) (*big.Rat, bool) {
	return boundOf(i, b, peers, exact)
}

func boundOf[T any](i *Elements, b *spec.Bound, peers Siblings, m arithmetic[T]) (T, bool) {
	switch {
	case b == nil:
		var none T
		return none, false
	case b.Expr != nil:
		return compute(i, b.Expr, peers, m)
	case b.Ref != "":
		return siblingNumber(i, b.Ref, peers, m)
	}
	return m.number(b.Int)
}

// compute is the number of the expression e, by the rules matter.js
// evaluates one with (packages/model/src/aspects/Constraint.ts:969-1096 at
// effbe2151): an operator needs both its operands, maxOf and minOf pass over
// an argument without a number (Constraint.ts:14-36).
func compute[T any](i *Elements, e *spec.BoundExpr, peers Siblings, m arithmetic[T]) (T, bool) {
	var out T
	switch e.Op {
	case spec.BoundNumber:
		return m.number(e.Num)
	case spec.BoundRef:
		return siblingNumber(i, e.Ref, peers, m)
	case spec.BoundMax, spec.BoundMin:
		found := false
		for n := range e.Args {
			v, ok := compute(i, &e.Args[n], peers, m)
			if !ok {
				continue
			}
			if !found || (e.Op == spec.BoundMax && m.less(out, v)) || (e.Op == spec.BoundMin && m.less(v, out)) {
				out, found = v, true
			}
		}
		return out, found
	case spec.BoundAdd, spec.BoundSub, spec.BoundMul, spec.BoundDiv, spec.BoundPow:
		if len(e.Args) != 2 {
			return out, false
		}
		l, okL := compute(i, &e.Args[0], peers, m)
		r, okR := compute(i, &e.Args[1], peers, m)
		if !okL || !okR {
			return out, false
		}
		return m.apply(e.Op, l, r)
	default:
		return out, false
	}
}

// siblingNumber is the number a reference names.
func siblingNumber[T any](i *Elements, ref string, peers Siblings, m arithmetic[T]) (T, bool) {
	v, ok := i.resolveName(ref, peers)
	if !ok {
		var none T
		return none, false
	}
	return m.number(v)
}

// applyFloat is l op r. matter.js's parser puts a unary minus into the base
// of a power, so a negative base is read as the negated power of its
// magnitude (Constraint.ts:1038-1061 at effbe2151).
func applyFloat(op spec.BoundOp, l, r float64) (float64, bool) {
	switch op {
	case spec.BoundAdd:
		return l + r, true
	case spec.BoundSub:
		return l - r, true
	case spec.BoundMul:
		return l * r, true
	case spec.BoundDiv:
		return l / r, true
	case spec.BoundPow:
		p := math.Pow(math.Abs(l), r)
		if l < 0 {
			p = -p
		}
		return p, true
	default:
		return 0, false
	}
}

// maxExactExponent bounds the exponent applyExact raises exactly (the
// snapshot states none beyond 64).
const maxExactExponent = 256

// applyExact is l op r exactly; a division by zero has no number. A power
// is exact for an integer base and a whole exponent up to maxExactExponent,
// where matter.js computes one above Number.MAX_SAFE_INTEGER as a BigInt
// (Constraint.ts:1049-1058 at effbe2151); any other goes through float64.
func applyExact(op spec.BoundOp, l, r *big.Rat) (*big.Rat, bool) {
	switch op {
	case spec.BoundAdd:
		return new(big.Rat).Add(l, r), true
	case spec.BoundSub:
		return new(big.Rat).Sub(l, r), true
	case spec.BoundMul:
		return new(big.Rat).Mul(l, r), true
	case spec.BoundDiv:
		if r.Sign() == 0 {
			return nil, false
		}
		return new(big.Rat).Quo(l, r), true
	case spec.BoundPow:
		if l.IsInt() && r.IsInt() && r.Sign() >= 0 && r.Num().IsInt64() && r.Num().Int64() <= maxExactExponent {
			p := new(big.Int).Exp(new(big.Int).Abs(l.Num()), r.Num(), nil)
			if l.Sign() < 0 {
				p.Neg(p)
			}
			return new(big.Rat).SetInt(p), true
		}
		base, _ := l.Float64()
		exponent, _ := r.Float64()
		p, _ := applyFloat(op, base, exponent)
		return ratOf(p)
	default:
		return nil, false
	}
}

// ratOf is a numeric value as an exact rational: an integer of any width
// exactly, a float as the binary value it holds; false for NaN, for an
// infinity and for anything but a number.
func ratOf(v any) (*big.Rat, bool) {
	v = specbase.Underlying(v)
	if n, ok := asInt(v); ok {
		return new(big.Rat).SetInt64(n), true
	}
	if n, ok := asUint(v); ok {
		return new(big.Rat).SetInt(new(big.Int).SetUint64(n)), true
	}
	if f, ok := asFloat(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return new(big.Rat).SetFloat64(f), true
	}
	return nil, false
}

// checkBounds refuses a definition with a bound expression that cannot be
// computed whatever the siblings hold ([ErrIllegalBound]), in an attribute's
// constraint, a field's or a list entry's.
func checkBounds(def *spec.Cluster) error {
	c := boundCheck{seen: map[*spec.Struct]bool{}}
	for n := range def.Attributes {
		a := &def.Attributes[n]
		c.element(def.Name+"."+a.Name, a.Type, a.Constraint)
	}
	for n := range def.Commands {
		c.fields(def.Name+"."+def.Commands[n].Name, def.Commands[n].Fields)
	}
	for n := range def.Events {
		c.fields(def.Name+"."+def.Events[n].Name, def.Events[n].Fields)
	}
	return c.err
}

// boundCheck walks a definition and keeps the first illegal bound; each
// struct is entered once.
type boundCheck struct {
	seen map[*spec.Struct]bool
	err  error
}

func (c *boundCheck) fields(where string, fields []spec.Field) {
	for n := range fields {
		c.element(where+"."+fields[n].Name, fields[n].Type, fields[n].Constraint)
	}
}

func (c *boundCheck) element(where string, t spec.Type, constraint spec.Constraint) {
	c.constraint(where, &constraint)
	if t.Entry != nil {
		c.element(where+"[]", t.Entry.Type, t.Entry.Constraint)
	}
	if t.Struct != nil && !c.seen[t.Struct] {
		c.seen[t.Struct] = true
		c.fields(where, t.Struct.Fields)
	}
}

func (c *boundCheck) constraint(where string, k *spec.Constraint) {
	for _, b := range []*spec.Bound{k.Value, k.Min, k.Max} {
		if b == nil || b.Expr == nil || c.err != nil {
			continue
		}
		if why := illegalExpr(b.Expr); why != "" {
			c.err = fmt.Errorf("%w: %s, constraint %q: %s", ErrIllegalBound, where, k.Text, why)
		}
	}
	if k.Entry != nil {
		c.constraint(where+"[]", k.Entry)
	}
	for n := range k.Parts {
		c.constraint(where, &k.Parts[n])
	}
}

// illegalExpr says why e is no expression, "" when it is one.
func illegalExpr(e *spec.BoundExpr) string {
	switch n := len(e.Args); e.Op {
	case spec.BoundUnresolved, spec.BoundNumber, spec.BoundRef:
		if n != 0 {
			return fmt.Sprintf("a leaf with %d operands", n)
		}
		if e.Op == spec.BoundRef && e.Ref == "" {
			return "a reference without a name"
		}
	case spec.BoundAdd, spec.BoundSub, spec.BoundMul, spec.BoundDiv, spec.BoundPow:
		if n != 2 {
			return fmt.Sprintf("an operator with %d operands, not 2", n)
		}
	case spec.BoundMax, spec.BoundMin:
		if n == 0 {
			return "a choice among no operands"
		}
	default:
		return fmt.Sprintf("no operation %d", e.Op)
	}
	for n := range e.Args {
		if why := illegalExpr(&e.Args[n]); why != "" {
			return why
		}
	}
	return ""
}
