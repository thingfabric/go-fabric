// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

type nested struct {
	Level    spec.Nullable[uint8]
	Note     *string
	V2two    uint8
	FreeForm any
}

// TestStructAndListChecks runs the struct and list checks over a
// synthetic definition: optional (pointer) and nullable fields, a field
// whose Go name the generator prefixes, a list of scalars with an entry
// constraint, a list without an entry type, and the shape refusals.
func TestStructAndListChecks(t *testing.T) {
	t.Parallel()
	max4 := spec.Constraint{Text: "max 4", Max: &spec.Bound{Int: 4}}
	st := &spec.Struct{Name: "Nested", Fields: []spec.Field{
		{ID: 0, Name: "level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Quality: spec.Quality{Nullable: true}, Constraint: spec.Constraint{Text: "max 10", Max: &spec.Bound{Int: 10}}},
		{ID: 1, Name: "note", Type: spec.Type{Kind: spec.KindString}, Constraint: max4},
		{ID: 2, Name: "2two", Type: spec.Type{Kind: spec.KindUint, Bits: 8}},
		{ID: 3, Name: "free-form", Type: spec.Type{Kind: spec.KindAny}},
	}}
	def := &spec.Cluster{ID: 0xFFF1_FC01, Name: "Synthetic", Revision: 1, Attributes: []spec.Attribute{
		{ID: 0, Name: "Nested", Type: spec.Type{Kind: spec.KindStruct, Struct: st}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 1, Name: "Bytes", Type: spec.Type{Kind: spec.KindList, Entry: &spec.Field{Name: "entry", Type: spec.Type{Kind: spec.KindUint, Bits: 8}}}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Constraint: spec.Constraint{Text: "all[min 1]", Entry: &spec.Constraint{Text: "min 1", Min: &spec.Bound{Int: 1}}}},
		{ID: 2, Name: "Untyped", Type: spec.Type{Kind: spec.KindList}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 3, Name: "Opaque", Type: spec.Type{Kind: spec.KindStruct}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 4, Name: "Missing", Type: spec.Type{Kind: spec.KindStruct, Struct: &spec.Struct{Fields: []spec.Field{{Name: "absent", Type: spec.Type{Kind: spec.KindBool}}}}}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
	}}
	inst, err := NewElements(def, Selection{})
	if err != nil {
		t.Fatal(err)
	}
	note, long := "ok", "too long"
	cases := []struct {
		attr  datatype.AttributeID
		value any
		ok    bool
	}{
		{0, nested{Level: spec.NullOf[uint8](), Note: &note, FreeForm: "x"}, true},
		{0, &nested{Level: spec.ValueOf[uint8](10), FreeForm: 1}, true},
		{0, nested{Level: spec.ValueOf[uint8](11)}, false},
		{0, nested{Note: &long}, false},
		{0, 7, false},
		{1, []uint8{1, 2}, true},
		{1, [2]uint64{1, 0}, false},
		{1, []any{uint8(1), nil}, false},
		{2, []string{"anything"}, true},
		{3, struct{ X int }{1}, true},
		{3, (*nested)(nil), false},
		{4, struct{ Other bool }{}, false},
	}
	for n, c := range cases {
		_, err := inst.CheckValue(c.attr, c.value, nil)
		if (err == nil) != c.ok {
			t.Errorf("case %d: attribute %d = %#v: %v", n, c.attr, c.value, err)
		}
	}
	if goFieldName("") != "X" || goFieldName("2two") != "V2two" || goFieldName("free-form") != "FreeForm" {
		t.Errorf("goFieldName: %q %q %q", goFieldName(""), goFieldName("2two"), goFieldName("free-form"))
	}
}

// TestDefaultValue holds the conversion of a rendered model default to the
// stored form.
func TestDefaultValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		a    spec.Attribute
		want any
		ok   bool
	}{
		{spec.Attribute{Type: spec.Type{Kind: spec.KindEnum, Bits: 8}, Default: spec.NumberDefault(2)}, uint8(2), true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Default: spec.NumberDefault(-1)}, nil, false},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindInt, Bits: 16}, Default: spec.NumberDefault(-5)}, int16(-5), true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindFloat32}, Default: spec.NumberDefault(0.5)}, float32(0.5), true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindString}, Default: spec.NumberDefault(1)}, nil, false},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindBool}, Default: spec.BoolDefault(true)}, true, true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindUint}, Default: spec.BoolDefault(true)}, nil, false},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindString}, Default: spec.StringDefault("XX")}, "XX", true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindAny}, Default: spec.StringDefault("0")}, nil, false},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindUint}, Default: spec.NullDefault{}}, nil, true},
		{spec.Attribute{Type: spec.Type{Kind: spec.KindUint}}, nil, false},
	}
	for n, c := range cases {
		if got, ok := defaultValue(&c.a); ok != c.ok || got != c.want {
			t.Errorf("case %d: %#v (%v), want %#v (%v)", n, got, ok, c.want, c.ok)
		}
	}
}
