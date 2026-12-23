// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	matterid "thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
)

// TestBoundNodeTypesAreComputed holds the bound expressions the generator
// reads (boundOperators, a reference, a dotted reference, a number) against
// the runtime that computes them (cluster/specserver/bound_expr.go): for
// each node type a "max" bound stated with it refuses the value above what
// it computes. A node the runtime does not know has no number and admits
// every value, so a type accepted here without the runtime's half fails
// this test (R2-P0-par-B05).
func TestBoundNodeTypesAreComputed(t *testing.T) {
	t.Parallel()
	const ref = `{"type":"reference","name":"peer"}`
	cases := map[string]struct {
		expr string
		max  uint64
	}{
		"+":         {`{"type":"+","lhs":6,"rhs":2}`, 8},
		"-":         {`{"type":"-","lhs":6,"rhs":2}`, 4},
		"*":         {`{"type":"*","lhs":6,"rhs":2}`, 12},
		"/":         {`{"type":"/","lhs":6,"rhs":2}`, 3},
		"^":         {`{"type":"^","lhs":6,"rhs":2}`, 36},
		"maxOf":     {`{"type":"maxOf","args":[6,2]}`, 6},
		"minOf":     {`{"type":"minOf","args":[6,2]}`, 2},
		"number":    {`12.5`, 12},
		"reference": {`{"type":"+","lhs":` + ref + `,"rhs":1}`, 41},
		".":         {`{"type":"+","lhs":{"type":".","lhs":{"type":"reference","name":"limits"},"rhs":{"type":"reference","name":"max"}},"rhs":1}`, 31},
	}
	for _, o := range boundOperators {
		if _, ok := cases[o.node]; !ok {
			t.Errorf("node type %q is accepted by the generator and has no case here", o.node)
		}
	}

	type limits struct{ Max uint8 }
	peers := func(id matterid.AttributeID) (any, bool) {
		switch id {
		case 1:
			return uint8(40), true
		case 2:
			return limits{Max: 30}, true
		}
		return nil, false
	}
	mandatory := schema.Conformance{Text: "M", Op: schema.ConfMandatory}
	attr := func(id uint32, name string, typ spec.Type, c spec.Constraint) spec.Attribute {
		return spec.Attribute{
			ID: matterid.AttributeID(id), Name: name, Type: typ, Conformance: mandatory, Constraint: c,
			Access: spec.Access{RW: spec.RWReadWrite, Read: matterid.PrivilegeView, Write: matterid.PrivilegeOperate},
		}
	}
	admits := func(t *testing.T, expr string, value uint64) bool {
		t.Helper()
		bound, err := boundOf(json.RawMessage(expr), "uint8", "integer")
		if err != nil {
			t.Fatalf("the generator refuses %s: %v", expr, err)
		}
		uint8Type := spec.Type{Kind: spec.KindUint, Bits: 8}
		inst, err := specserver.NewElements(&spec.Cluster{ID: 0xFFF1_FC03, Name: "Bound", Revision: 1, Attributes: []spec.Attribute{
			attr(0, "Test", uint8Type, spec.Constraint{Text: "max …", Max: &bound}),
			attr(1, "Peer", uint8Type, spec.Constraint{}),
			attr(2, "Limits", uint8Type, spec.Constraint{}),
		}}, specserver.Selection{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = inst.ValidateWrite(0, value, peers)
		if err == nil {
			return true
		}
		var sce im.StatusCodeError
		if !errors.As(err, &sce) || sce.MatterStatusCode() != contract.StatusConstraintError {
			t.Fatalf("%s with %d: %v, want success or CONSTRAINT_ERROR", expr, value, err)
		}
		return false
	}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		c := cases[name]
		if !admits(t, c.expr, c.max) || admits(t, c.expr, c.max+1) {
			t.Errorf("%s: max %s does not hold at %d: the runtime computes another bound or none", name, c.expr, c.max)
		}
	}

	// What the guard is for: a bound without a number admits every value,
	// so the generator refuses a node type it does not know and keeps a unit
	// the type does not scale as one.
	if _, err := boundOf(json.RawMessage(`{"type":"%","lhs":6,"rhs":2}`), "uint8", "integer"); err == nil {
		t.Error("the generator accepts an unknown node")
	}
	if !admits(t, `{"type":"celsius","value":12.7}`, 255) {
		t.Error("a unit its type does not scale refuses a value")
	}
}
