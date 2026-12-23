// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"
)

// TestNewElementsRefusesAnIllegalBound: a hand-written definition whose bound
// expression forgets its operation, or has the wrong operands, is refused
// with the element named, wherever the constraint stands; a bound the
// siblings leave open is not.
func TestNewElementsRefusesAnIllegalBound(t *testing.T) {
	t.Parallel()
	mandatory := schema.Conformance{Op: schema.ConfMandatory}
	number := spec.Type{Kind: spec.KindUint, Bits: 8}
	bounded := func(e spec.BoundExpr) spec.Constraint {
		return spec.Constraint{Text: "max …", Max: &spec.Bound{Expr: &e}}
	}
	attribute := func(typ spec.Type, c spec.Constraint) *spec.Cluster {
		return &spec.Cluster{ID: 0xFFF1_FC21, Name: "C", Revision: 1, Attributes: []spec.Attribute{{ID: 0, Name: "A", Type: typ, Constraint: c, Conformance: mandatory}}}
	}
	for _, c := range []struct {
		name string
		e    spec.BoundExpr
		want string
	}{
		{"no operation", spec.BoundExpr{Num: 5}, "no operation 0"},
		{"an unknown operation", spec.BoundExpr{Op: 99}, "no operation 99"},
		{"one operand", spec.BoundExpr{Op: spec.BoundSub, Args: []spec.BoundExpr{num(1)}}, "with 1 operands"},
		{"three operands", spec.BoundExpr{Op: spec.BoundAdd, Args: []spec.BoundExpr{num(1), num(2), num(3)}}, "with 3 operands"},
		{"no operands of maxOf", spec.BoundExpr{Op: spec.BoundMax}, "among no operands"},
		{"a leaf with operands", spec.BoundExpr{Op: spec.BoundNumber, Args: []spec.BoundExpr{num(1)}}, "a leaf with 1"},
		{"a reference to nothing", spec.BoundExpr{Op: spec.BoundRef}, "without a name"},
		{"deep in the tree", op2(spec.BoundAdd, num(1), op2(spec.BoundMul, num(2), spec.BoundExpr{})), "no operation 0"},
	} {
		if _, err := NewElements(attribute(number, bounded(c.e)), Selection{}); !errors.Is(err, ErrIllegalBound) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "C.A") {
			t.Errorf("%s: %v, want ErrIllegalBound with %q", c.name, err, c.want)
		}
	}
	bad := bounded(spec.BoundExpr{})
	field := spec.Field{ID: 0, Name: "F", Type: number, Constraint: bad, Conformance: mandatory}
	recursive := &spec.Struct{Name: "S"}
	recursive.Fields = []spec.Field{{ID: 0, Name: "Next", Type: spec.Type{Kind: spec.KindStruct, Struct: recursive}}, field}
	for name, def := range map[string]*spec.Cluster{
		"a list entry's constraint": attribute(spec.Type{Kind: spec.KindList}, spec.Constraint{Entry: &bad}),
		"an alternative":            attribute(number, spec.Constraint{Parts: []spec.Constraint{{}, bad}}),
		"an entry type":             attribute(spec.Type{Kind: spec.KindList, Entry: &field}, spec.Constraint{}),
		"a recursive struct":        attribute(spec.Type{Kind: spec.KindStruct, Struct: recursive}, spec.Constraint{}),
		"a command":                 {ID: 0xFFF1_FC21, Name: "C", Revision: 1, Commands: []spec.Command{{ID: 0, Name: "Go", Fields: []spec.Field{field}}}},
		"an event":                  {ID: 0xFFF1_FC21, Name: "C", Revision: 1, Events: []spec.Event{{ID: 0, Name: "Gone", Fields: []spec.Field{field}}}},
	} {
		if _, err := NewElements(def, Selection{}); !errors.Is(err, ErrIllegalBound) {
			t.Errorf("%s: %v, want ErrIllegalBound", name, err)
		}
	}
	for _, e := range []spec.BoundExpr{{Op: spec.BoundUnresolved}, ref("nobody"), op2(spec.BoundAdd, ref("nobody"), num(1)), {Op: spec.BoundMin, Args: []spec.BoundExpr{num(1)}}} {
		if _, err := NewElements(attribute(number, bounded(e)), Selection{}); err != nil {
			t.Errorf("%+v: %v", e, err)
		}
	}
}
